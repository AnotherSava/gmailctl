package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/gmail/v1"

	"github.com/mbrt/gmailctl/internal/engine/api"
	"github.com/mbrt/gmailctl/internal/fakegmail"
)

const backfillTestConfig = `{
  version: 'v1alpha3',
  labels: [{ name: 'ads' }, { name: 'ads/deal' }],
  rules: [
    {
      filter: { from: 'deals@shop.example' },
      actions: { labels: ['ads/deal'], archive: true, markRead: true },
    },
  ],
}
`

const backfillTestQuery = "from:deals@shop.example"

// fakeProvider serves the same fake Gmail for filter management and backfill.
type fakeProvider struct {
	svc *gmail.Service
}

func (p fakeProvider) Service(context.Context, string) (*gmail.Service, error) {
	return p.svc, nil
}

func (p fakeProvider) BackfillService(context.Context, string) (*gmail.Service, error) {
	return p.svc, nil
}

func (fakeProvider) ResetConfig(string) error { return nil }

func (fakeProvider) InitConfig(string, int) error { return nil }

type backfillEnv struct {
	mb      *fakegmail.Mailbox
	gapi    *api.GmailAPI
	cfgPath string
	logPath string
}

func newBackfillEnv(t *testing.T) backfillEnv {
	mb := fakegmail.NewMailbox()
	mb.AddMessage("m1", "INBOX", "UNREAD")
	mb.AddMessage("m2", "INBOX", "UNREAD")
	mb.SetQuery(backfillTestQuery, "m1")
	svc := fakegmail.NewServiceWithMailbox(context.Background(), t, mb)

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.jsonnet")
	require.Nil(t, os.WriteFile(cfgPath, []byte(backfillTestConfig), 0600))

	saved := struct {
		provider         GmailAPIProvider
		cfgDir, color    string
		backfill, dryRun bool
		max              int
		in               *bufio.Reader
	}{APIProvider, cfgDir, colorFlag, applyBackfill, applyBackfillDryRun, applyBackfillMax, stdin}
	t.Cleanup(func() {
		APIProvider, cfgDir, colorFlag = saved.provider, saved.cfgDir, saved.color
		applyBackfill, applyBackfillDryRun, applyBackfillMax = saved.backfill, saved.dryRun, saved.max
		stdin = saved.in
	})
	APIProvider = fakeProvider{svc}
	cfgDir = dir
	colorFlag = "never"

	return backfillEnv{
		mb:      mb,
		gapi:    api.NewFromService(svc),
		cfgPath: cfgPath,
		logPath: filepath.Join(dir, "backfill-log.jsonl"),
	}
}

// runInput feeds the prompts of the next command the given answers.
func (backfillEnv) runInput(answers string) {
	stdin = bufio.NewReader(strings.NewReader(answers))
}

func (e backfillEnv) runIDs(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(e.logPath)
	require.Nil(t, err)
	var ids []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var entry struct {
			RunID string `json:"run_id"`
		}
		require.Nil(t, json.Unmarshal([]byte(line), &entry))
		ids = append(ids, entry.RunID)
	}
	return ids
}

func TestApplyBackfillAndUndo(t *testing.T) {
	env := newBackfillEnv(t)
	applyBackfill = true

	// Both answers arrive at once, as from a pipe: apply, then backfill.
	env.runInput("y\ny\n")
	require.Nil(t, apply(env.cfgPath, true, false))

	fs, err := env.gapi.ListFilters()
	require.Nil(t, err)
	assert.Len(t, fs, 1)
	lbs, err := env.gapi.ListLabels()
	require.Nil(t, err)
	var dealID string
	for _, l := range lbs {
		if l.Name == "ads/deal" {
			dealID = l.ID
		}
	}
	require.NotEmpty(t, dealID)
	assert.Equal(t, []string{dealID}, env.mb.Labels("m1"))
	assert.Equal(t, []string{"INBOX", "UNREAD"}, env.mb.Labels("m2"), "unmatched mail is untouched")

	ids := env.runIDs(t)
	require.Len(t, ids, 1)
	require.Nil(t, undoBackfill(ids[0], false))
	assert.Equal(t, []string{"INBOX", "UNREAD"}, env.mb.Labels("m1"))
	assert.Error(t, undoBackfill(ids[0], false), "a run is undone once")
}

func TestApplyBackfillDryRunChangesNothing(t *testing.T) {
	env := newBackfillEnv(t)
	applyBackfillDryRun = true

	env.runInput("")
	require.Nil(t, apply(env.cfgPath, true, false))

	fs, err := env.gapi.ListFilters()
	require.Nil(t, err)
	assert.Empty(t, fs, "filters are not applied")
	lbs, err := env.gapi.ListLabels()
	require.Nil(t, err)
	assert.Empty(t, lbs, "labels are not created")
	assert.Equal(t, []string{"INBOX", "UNREAD"}, env.mb.Labels("m1"))
	assert.Equal(t, 0, env.mb.BatchModifyCalls())
	assert.NoFileExists(t, env.logPath)
}

func TestApplyBackfillOverCapDeclined(t *testing.T) {
	env := newBackfillEnv(t)
	applyBackfill = true
	applyBackfillMax = 0

	// Apply, then decline the filter that is over the cap.
	env.runInput("y\nn\n")
	require.Nil(t, apply(env.cfgPath, true, false))

	fs, err := env.gapi.ListFilters()
	require.Nil(t, err)
	assert.Len(t, fs, 1, "the filters are applied")
	assert.Equal(t, []string{"INBOX", "UNREAD"}, env.mb.Labels("m1"))
	assert.NoFileExists(t, env.logPath)
}

func TestApplyBackfillDeclined(t *testing.T) {
	env := newBackfillEnv(t)
	applyBackfill = true

	// --yes skips only the apply prompt; the backfill still asks.
	env.runInput("n\n")
	require.Nil(t, apply(env.cfgPath, false, false))

	assert.Equal(t, []string{"INBOX", "UNREAD"}, env.mb.Labels("m1"))
	assert.NoFileExists(t, env.logPath)
}

// applyWithoutBackfill puts the test config's filter in Gmail and leaves the
// mail as it was.
func (e backfillEnv) applyWithoutBackfill(t *testing.T) {
	t.Helper()
	require.Nil(t, apply(e.cfgPath, false, false))
	require.Equal(t, []string{"INBOX", "UNREAD"}, e.mb.Labels("m1"))
}

func TestBackfillRunExistingFilter(t *testing.T) {
	env := newBackfillEnv(t)
	env.applyWithoutBackfill(t)

	env.runInput("y\n")
	require.Nil(t, backfillExisting([]string{"DEALS@shop"}, false, false, 1000))

	lbs, err := env.gapi.ListLabels()
	require.Nil(t, err)
	var dealID string
	for _, l := range lbs {
		if l.Name == "ads/deal" {
			dealID = l.ID
		}
	}
	assert.Equal(t, []string{dealID}, env.mb.Labels("m1"))
	assert.Equal(t, []string{"INBOX", "UNREAD"}, env.mb.Labels("m2"), "unmatched mail is untouched")
	assert.Len(t, env.runIDs(t), 1)
}

func TestBackfillRunDryRunChangesNothing(t *testing.T) {
	env := newBackfillEnv(t)
	env.applyWithoutBackfill(t)

	env.runInput("")
	require.Nil(t, backfillExisting(nil, true, true, 1000))

	assert.Equal(t, []string{"INBOX", "UNREAD"}, env.mb.Labels("m1"))
	assert.Equal(t, 0, env.mb.BatchModifyCalls())
	assert.NoFileExists(t, env.logPath)
}

func TestBackfillRunNoMatchingFilter(t *testing.T) {
	env := newBackfillEnv(t)
	env.applyWithoutBackfill(t)

	env.runInput("")
	assert.Error(t, backfillExisting([]string{"nobody@example"}, false, false, 1000))
	assert.Equal(t, 0, env.mb.BatchModifyCalls())
}
