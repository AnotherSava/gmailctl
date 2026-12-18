package backfill

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/api/googleapi"

	"github.com/mbrt/gmailctl/internal/engine/api"
	exportapi "github.com/mbrt/gmailctl/internal/engine/export/api"
	"github.com/mbrt/gmailctl/internal/engine/filter"
	"github.com/mbrt/gmailctl/internal/engine/gmail"
	"github.com/mbrt/gmailctl/internal/engine/label"
	"github.com/mbrt/gmailctl/internal/fakegmail"
)

var (
	runTime  = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	undoTime = runTime.Add(time.Minute)
)

const dealsQuery = "from:deals@shop.example"

var dealsFilter = filter.Filter{
	Criteria: filter.Criteria{From: "deals@shop.example"},
	Action:   filter.Actions{AddLabel: "ads/deal", Archive: true, MarkRead: true},
}

type fixture struct {
	mb     *fakegmail.Mailbox
	client *Client
	gapi   *api.GmailAPI
	log    *Log
}

func newFixture(t *testing.T, labels ...string) fixture {
	t.Helper()
	ctx := context.Background()
	mb := fakegmail.NewMailbox()
	svc := fakegmail.NewServiceWithMailbox(ctx, t, mb)
	gapi := api.NewFromService(svc)
	var lbs label.Labels
	for _, l := range labels {
		lbs = append(lbs, label.Label{Name: l})
	}
	require.Nil(t, gapi.AddLabels(lbs))
	return fixture{
		mb:     mb,
		client: NewClient(svc),
		gapi:   gapi,
		log:    NewLog(filepath.Join(t.TempDir(), "backfill-log.jsonl")),
	}
}

func (f fixture) labelMap(t *testing.T) exportapi.LabelMap {
	t.Helper()
	lbs, err := f.gapi.ListLabels()
	require.Nil(t, err)
	return exportapi.NewLabelMap(lbs)
}

func (f fixture) labelID(t *testing.T, name string) string {
	t.Helper()
	id, ok := f.labelMap(t).NameToID(name)
	require.True(t, ok, name)
	return id
}

func (f fixture) plan(t *testing.T, fs ...filter.Filter) Plan {
	t.Helper()
	ctx := context.Background()
	targets, err := NewTargets(fs, f.labelMap(t))
	require.Nil(t, err)
	require.Nil(t, FindMatches(ctx, f.client, targets))
	p, err := NewPlan(ctx, f.client, targets)
	require.Nil(t, err)
	return p
}

func TestNewTargetsActions(t *testing.T) {
	lmap := exportapi.NewLabelMap(label.Labels{{ID: "Label_1", Name: "ads"}})
	fs := filter.Filters{
		{
			Criteria: filter.Criteria{From: "a@example.com"},
			Action: filter.Actions{
				AddLabel:         "ads",
				Category:         gmail.CategoryPromotions,
				Archive:          true,
				MarkRead:         true,
				Star:             true,
				MarkNotImportant: true,
			},
		},
		{
			Criteria: filter.Criteria{Subject: "invoice", Query: "has:attachment"},
			Action:   filter.Actions{Delete: true, MarkNotSpam: true, Forward: "me@example.com"},
		},
	}

	ts, err := NewTargets(fs, lmap)
	require.Nil(t, err)
	require.Len(t, ts, 2)

	assert.Equal(t, "from:a@example.com", ts[0].Query)
	assert.True(t, ts[0].Runnable())
	assert.ElementsMatch(t, []string{
		"label ads", "label category promotions", "star",
		"archive", "mark as read", "mark as not important",
	}, ts[0].Actions())
	assert.Empty(t, ts[0].Skipped)

	assert.Equal(t, "subject:invoice has:attachment", ts[1].Query)
	assert.False(t, ts[1].Runnable(), "delete, never-spam and forward are never backfilled")
	assert.Len(t, ts[1].Skipped, 3)
	assert.Contains(t, strings.Join(ts[1].Skipped, "\n"), "forward to me@example.com")
}

func TestNewTargetsUnknownLabel(t *testing.T) {
	_, err := NewTargets(filter.Filters{dealsFilter}, exportapi.NewLabelMap(nil))
	assert.NotNil(t, err)
}

func TestRunAndUndo(t *testing.T) {
	f := newFixture(t, "ads/deal")
	deal := f.labelID(t, "ads/deal")
	f.mb.AddMessage("m1", "INBOX", "UNREAD")
	f.mb.AddMessage("m2", "INBOX", deal) // Already labeled.
	f.mb.AddMessage("m3", deal)          // Already labeled, archived and read.
	f.mb.AddMessage("m4", "INBOX", "UNREAD", "SPAM")
	f.mb.AddMessage("m5", "INBOX", "UNREAD") // Not matched.
	f.mb.SetQuery(dealsQuery, "m1", "m2", "m3", "m4")

	p := f.plan(t, dealsFilter)
	require.Len(t, p, 1)
	assert.Equal(t, []string{"m1", "m2", "m3"}, p[0].Target.MessageIDs, "Spam is left out")
	assert.Equal(t, 2, p[0].Changed())
	assert.Equal(t, 1, p[0].Unchanged)

	runID, err := Execute(context.Background(), f.client, p, f.log, runTime)
	require.Nil(t, err)
	assert.Equal(t, "20261217-100000", runID)

	assert.Equal(t, sorted(deal), f.mb.Labels("m1"))
	assert.Equal(t, sorted(deal), f.mb.Labels("m2"))
	assert.Equal(t, sorted(deal), f.mb.Labels("m3"))
	assert.Equal(t, sorted("INBOX", "UNREAD", "SPAM"), f.mb.Labels("m4"))
	assert.Equal(t, sorted("INBOX", "UNREAD"), f.mb.Labels("m5"))

	entries, err := RunEntries(f.log, runID)
	require.Nil(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, []string{"m1"}, entries[0].MessageIDs)
	assert.Equal(t, []string{deal}, labelIDs(entries[0].Added))
	assert.Equal(t, "ads/deal", entries[0].Added[0].Name)
	assert.Equal(t, []string{"INBOX", "UNREAD"}, labelIDs(entries[0].Removed))
	assert.Equal(t, []string{"m2"}, entries[1].MessageIDs)
	assert.Empty(t, entries[1].Added)
	assert.Equal(t, []string{"INBOX"}, labelIDs(entries[1].Removed))

	undoID, err := Undo(context.Background(), f.client, f.log, entries, undoTime)
	require.Nil(t, err)
	assert.Equal(t, "20261217-100100", undoID)

	// Undo restores exactly what the run changed: m2 keeps the label it
	// already had and m3 stays archived.
	assert.Equal(t, sorted("INBOX", "UNREAD"), f.mb.Labels("m1"))
	assert.Equal(t, sorted("INBOX", deal), f.mb.Labels("m2"))
	assert.Equal(t, sorted(deal), f.mb.Labels("m3"))

	_, err = RunEntries(f.log, runID)
	assert.ErrorContains(t, err, "already undone by run "+undoID)
}

func TestOverlappingFiltersChangeOnce(t *testing.T) {
	f := newFixture(t, "ads/deal")
	f.mb.AddMessage("m1", "INBOX", "UNREAD")
	f.mb.SetQuery(dealsQuery, "m1")
	f.mb.SetQuery("subject:sale", "m1")
	archive := filter.Filter{
		Criteria: filter.Criteria{Subject: "sale"},
		Action:   filter.Actions{Archive: true},
	}

	p := f.plan(t, dealsFilter, archive)
	require.Len(t, p, 2)
	assert.Equal(t, 1, p[0].Changed())
	assert.Equal(t, 0, p[1].Changed(), "the first filter already archives m1")
	assert.Equal(t, 1, p[1].Unchanged)
}

func TestLargeRunIsChunked(t *testing.T) {
	f := newFixture(t)
	const n = 2*MaxBatchModify + 500
	var ids []string
	for i := range n {
		id := fmt.Sprintf("m%04d", i)
		f.mb.AddMessage(id, "INBOX")
		ids = append(ids, id)
	}
	f.mb.SetQuery("list:news.example", ids...)
	archive := filter.Filter{
		Criteria: filter.Criteria{Query: "list:news.example"},
		Action:   filter.Actions{Archive: true},
	}

	p := f.plan(t, archive)
	assert.Len(t, p[0].Target.MessageIDs, n, "all result pages are read")
	assert.Equal(t, n, p[0].Changed())

	runID, err := Execute(context.Background(), f.client, p, f.log, runTime)
	require.Nil(t, err)
	assert.Equal(t, 3, f.mb.BatchModifyCalls())
	assert.Empty(t, f.mb.Labels(ids[n-1]))

	entries, err := RunEntries(f.log, runID)
	require.Nil(t, err)
	require.Len(t, entries, 3)
	assert.Len(t, entries[0].MessageIDs, MaxBatchModify)
	assert.Len(t, entries[2].MessageIDs, 500)
}

func TestPartialUndoResumes(t *testing.T) {
	f := newFixture(t, "ads/deal")
	deal := f.labelID(t, "ads/deal")
	f.mb.AddMessage("m1", "INBOX")
	f.mb.AddMessage("m2", "INBOX", deal)
	f.mb.SetQuery(dealsQuery, "m1", "m2")

	runID, err := Execute(context.Background(), f.client, f.plan(t, dealsFilter), f.log, runTime)
	require.Nil(t, err)
	entries, err := RunEntries(f.log, runID)
	require.Nil(t, err)
	require.Len(t, entries, 2)

	// Undo goes newest first: m2's archive reverses, then reversing m1,
	// deleted forever since the run, fails.
	f.mb.DeleteMessage("m1")
	undoID, err := Undo(context.Background(), f.client, f.log, entries, undoTime)
	assert.NotNil(t, err)
	assert.NotEmpty(t, undoID, "the reversed part is logged")
	assert.Contains(t, f.mb.Labels("m2"), "INBOX")

	rest, err := RunEntries(f.log, runID)
	require.Nil(t, err)
	require.Len(t, rest, 1)
	assert.Equal(t, []string{"m1"}, rest[0].MessageIDs)
}

func TestUndoAfterLabelDeleted(t *testing.T) {
	f := newFixture(t, "ads/deal")
	deal := f.labelID(t, "ads/deal")
	f.mb.AddMessage("m1", "INBOX", "UNREAD")
	f.mb.AddMessage("m2", "INBOX")
	f.mb.SetQuery(dealsQuery, "m1")
	f.mb.SetQuery("from:x", "m2")
	labelOnly := filter.Filter{
		Criteria: filter.Criteria{From: "x"},
		Action:   filter.Actions{AddLabel: "ads/deal"},
	}

	// The run labels and archives m1, and only labels m2: after the label
	// is deleted, m2's batch has nothing left to reverse.
	runID, err := Execute(context.Background(), f.client, f.plan(t, dealsFilter, labelOnly), f.log, runTime)
	require.Nil(t, err)
	entries, err := RunEntries(f.log, runID)
	require.Nil(t, err)
	require.Len(t, entries, 2)

	require.Nil(t, f.gapi.DeleteLabels([]string{deal}))
	calls := f.mb.BatchModifyCalls()
	undoID, err := Undo(context.Background(), f.client, f.log, entries, undoTime)
	require.Nil(t, err)
	assert.Contains(t, f.mb.Labels("m1"), "INBOX")
	assert.Contains(t, f.mb.Labels("m1"), "UNREAD")
	assert.Equal(t, calls+1, f.mb.BatchModifyCalls(), "m2's batch needs no call")

	all, err := f.log.entries()
	require.Nil(t, err)
	for _, e := range all {
		if e.RunID == undoID {
			assert.Empty(t, e.Removed, "the deleted label is not logged as removed")
		}
	}
	_, err = RunEntries(f.log, runID)
	assert.ErrorContains(t, err, "already undone")
}

func TestRunIDsAreUnique(t *testing.T) {
	f := newFixture(t)
	f.mb.AddMessage("m1", "INBOX")
	f.mb.SetQuery("from:x", "m1")
	archive := filter.Filter{Criteria: filter.Criteria{From: "x"}, Action: filter.Actions{Archive: true}}

	runID, err := Execute(context.Background(), f.client, f.plan(t, archive), f.log, runTime)
	require.Nil(t, err)
	entries, err := RunEntries(f.log, runID)
	require.Nil(t, err)

	// An undo in the same second gets its own ID.
	undoID, err := Undo(context.Background(), f.client, f.log, entries, runTime)
	require.Nil(t, err)
	assert.Equal(t, runID+"-2", undoID)
	assert.Equal(t, []string{"INBOX"}, f.mb.Labels("m1"))

	_, err = RunEntries(f.log, runID)
	assert.ErrorContains(t, err, "already undone")
	undoEntries, err := RunEntries(f.log, undoID)
	require.Nil(t, err, "an undo can itself be undone")
	assert.Equal(t, []string{"INBOX"}, labelIDs(undoEntries[0].Added))
}

func TestRunEntriesUnknownRun(t *testing.T) {
	log := NewLog(filepath.Join(t.TempDir(), "backfill-log.jsonl"))
	_, err := RunEntries(log, "20990101-000000")
	assert.ErrorContains(t, err, "not in")
}

func TestLogFileIsPrivate(t *testing.T) {
	f := newFixture(t)
	f.mb.AddMessage("m1", "INBOX")
	f.mb.SetQuery("from:x", "m1")
	archive := filter.Filter{Criteria: filter.Criteria{From: "x"}, Action: filter.Actions{Archive: true}}

	_, err := Execute(context.Background(), f.client, f.plan(t, archive), f.log, runTime)
	require.Nil(t, err)
	st, err := os.Stat(f.log.path)
	require.Nil(t, err)
	if os.PathSeparator == '/' {
		assert.Equal(t, os.FileMode(0600), st.Mode().Perm())
	}
}

func TestDryRunPlansNewLabels(t *testing.T) {
	f := newFixture(t)
	f.mb.AddMessage("m1", "INBOX", "UNREAD")
	f.mb.SetQuery(dealsQuery, "m1")
	lbs, err := f.gapi.ListLabels()
	require.Nil(t, err)

	lmap := DryRunLabelMap(lbs, filter.Filters{dealsFilter})
	targets, err := NewTargets(filter.Filters{dealsFilter}, lmap)
	require.Nil(t, err)
	assert.Contains(t, targets[0].Actions(), "label ads/deal (new label)")

	ctx := context.Background()
	require.Nil(t, FindMatches(ctx, f.client, targets))
	p, err := NewPlan(ctx, f.client, targets)
	require.Nil(t, err)
	assert.Equal(t, 1, p[0].Changed())
	assert.Equal(t, 0, f.mb.BatchModifyCalls(), "planning changes nothing")
}

func TestIsRetryable(t *testing.T) {
	assert.True(t, isRetryable(&googleapi.Error{Code: 429}))
	assert.True(t, isRetryable(&googleapi.Error{Code: 503}))
	assert.True(t, isRetryable(fmt.Errorf("wrapped: %w", &googleapi.Error{
		Code:   403,
		Errors: []googleapi.ErrorItem{{Reason: "userRateLimitExceeded"}},
	})))
	assert.False(t, isRetryable(&googleapi.Error{Code: 403}))
	assert.False(t, isRetryable(&googleapi.Error{Code: 400}))
	assert.False(t, isRetryable(fmt.Errorf("plain")))
}

func sorted(ls ...string) []string {
	res := append([]string{}, ls...)
	sort.Strings(res)
	return res
}
