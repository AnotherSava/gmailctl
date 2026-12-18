package backfill

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/mbrt/gmailctl/internal/errors"
)

// runIDLayout makes run IDs short enough to type and readable as the local
// time the run started.
const runIDLayout = "20060102-150405"

// newRunID returns an ID for a run starting now that no logged run has, so
// a run and its undo started within the same second stay apart.
func (l *Log) newRunID(now time.Time) (string, error) {
	all, err := l.entries()
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, e := range all {
		taken[e.RunID] = true
	}
	base := now.Format(runIDLayout)
	id := base
	for n := 2; taken[id]; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	return id, nil
}

// Entry is one line of the run log: one batch of messages that Gmail
// changed in the same way.
type Entry struct {
	RunID string `json:"run_id"`
	// Batch numbers the entries of a run from 0, in the order they ran.
	Batch int       `json:"batch"`
	Time  time.Time `json:"time"`
	// UndoOf and UndoOfBatch are set on the entries of an undo run, to the
	// run and batch each one reverses.
	UndoOf      string     `json:"undo_of,omitempty"`
	UndoOfBatch *int       `json:"undo_of_batch,omitempty"`
	Query       string     `json:"query"`
	Added       []LabelRef `json:"added"`
	Removed     []LabelRef `json:"removed"`
	MessageIDs  []string   `json:"message_ids"`
}

// Log is the JSON Lines file recording every backfill and undo run.
type Log struct {
	path string
}

// NewLog returns the log stored at path.
func NewLog(path string) *Log {
	return &Log{path: path}
}

func (l *Log) append(e Entry) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func (l *Log) entries() ([]Entry, error) {
	f, err := os.Open(l.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var res []Entry
	sc := bufio.NewScanner(f)
	// One entry holds up to MaxBatchModify message IDs, more than the
	// scanner's default 64KB line limit allows for.
	sc.Buffer(nil, 16<<20)
	for line := 1; sc.Scan(); line++ {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", l.path, line, err)
		}
		res = append(res, e)
	}
	return res, sc.Err()
}

// Execute applies the plan and returns the run ID. Each batch is logged as
// soon as Gmail accepts it, so after a failure the run ID is still returned
// and undo reverses the part that ran.
func Execute(ctx context.Context, c *Client, p Plan, log *Log, now time.Time) (string, error) {
	runID, err := log.newRunID(now)
	if err != nil {
		return "", fmt.Errorf("reading the run log: %w", err)
	}
	batch := 0
	for _, tp := range p {
		for _, ch := range tp.Changes {
			for _, ids := range chunks(ch.MessageIDs, MaxBatchModify) {
				if err := c.Modify(ctx, ids, labelIDs(ch.Add), labelIDs(ch.Remove)); err != nil {
					return runIDIf(batch > 0, runID), fmt.Errorf("changing messages matching %q: %w", ch.Query, err)
				}
				e := Entry{
					RunID:      runID,
					Batch:      batch,
					Time:       now.UTC(),
					Query:      ch.Query,
					Added:      ch.Add,
					Removed:    ch.Remove,
					MessageIDs: ids,
				}
				batch++
				if err := log.append(e); err != nil {
					return runID, fmt.Errorf("writing the run log: %w", err)
				}
			}
		}
	}
	return runIDIf(batch > 0, runID), nil
}

func runIDIf(ran bool, runID string) string {
	if ran {
		return runID
	}
	return ""
}

// RunEntries returns the entries of a run that no undo has reversed yet, in
// the order they ran. After an undo that failed part way, this is the part it
// did not reach. It fails when the run is not in the log or is fully undone.
func RunEntries(log *Log, runID string) ([]Entry, error) {
	all, err := log.entries()
	if err != nil {
		return nil, err
	}
	reversed := map[int]string{}
	for _, e := range all {
		if e.UndoOf == runID && e.UndoOfBatch != nil {
			reversed[*e.UndoOfBatch] = e.RunID
		}
	}
	var res []Entry
	found := false
	lastUndo := ""
	for _, e := range all {
		if e.RunID != runID {
			continue
		}
		found = true
		if u, ok := reversed[e.Batch]; ok {
			lastUndo = u
			continue
		}
		res = append(res, e)
	}
	if !found {
		return nil, errors.WithDetails(fmt.Errorf("run %s is not in %s", runID, log.path),
			"Run IDs are printed at the end of each backfill and stored in the run log.")
	}
	if len(res) == 0 {
		return nil, fmt.Errorf("run %s was already undone by run %s", runID, lastUndo)
	}
	return res, nil
}

// Undo reverses the label changes of a run's entries, newest first, and
// logs the reversal as a run of its own, whose ID it returns.
//
// A label the run added that has since been deleted is left out of the
// reversal: deleting it already took it off every message, and Gmail rejects
// a whole batchModify that names an unknown label.
func Undo(ctx context.Context, c *Client, log *Log, entries []Entry, now time.Time) (string, error) {
	runID, err := log.newRunID(now)
	if err != nil {
		return "", fmt.Errorf("reading the run log: %w", err)
	}
	live, err := c.LabelIDs(ctx)
	if err != nil {
		return "", err
	}
	batch := 0
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		var remove []LabelRef
		for _, l := range e.Added {
			if live[l.ID] {
				remove = append(remove, l)
			}
		}
		if len(e.Removed) > 0 || len(remove) > 0 {
			if err := c.Modify(ctx, e.MessageIDs, labelIDs(e.Removed), labelIDs(remove)); err != nil {
				return runIDIf(batch > 0, runID), fmt.Errorf("reversing changes to messages matching %q: %w", e.Query, err)
			}
		}
		u := Entry{
			RunID:       runID,
			Batch:       batch,
			Time:        now.UTC(),
			UndoOf:      e.RunID,
			UndoOfBatch: &e.Batch,
			Query:       e.Query,
			Added:       e.Removed,
			Removed:     remove,
			MessageIDs:  e.MessageIDs,
		}
		batch++
		if err := log.append(u); err != nil {
			return runID, fmt.Errorf("writing the run log: %w", err)
		}
	}
	return runID, nil
}

func labelIDs(ls []LabelRef) []string {
	res := make([]string, len(ls))
	for i, l := range ls {
		res[i] = l.ID
	}
	return res
}

func chunks(ids []string, size int) [][]string {
	var res [][]string
	for len(ids) > size {
		res = append(res, ids[:size])
		ids = ids[size:]
	}
	if len(ids) > 0 {
		res = append(res, ids)
	}
	return res
}
