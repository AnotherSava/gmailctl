// Package backfill runs Gmail filters against mail already in the mailbox,
// which Gmail itself only does for mail that arrives after a filter exists.
package backfill

import (
	"context"
	"fmt"
	"strings"

	"github.com/mbrt/gmailctl/internal/engine/export/api"
	"github.com/mbrt/gmailctl/internal/engine/filter"
	"github.com/mbrt/gmailctl/internal/engine/label"
	"github.com/mbrt/gmailctl/internal/stringset"
)

// System label IDs, as used by the api export package.
const (
	labelIDInbox     = "INBOX"
	labelIDUnread    = "UNREAD"
	labelIDStarred   = "STARRED"
	labelIDImportant = "IMPORTANT"
	labelIDTrash     = "TRASH"
	labelIDSpam      = "SPAM"
	categoryPrefix   = "CATEGORY_"
)

// pendingLabelPrefix marks the ID of a label that apply has not created yet,
// so a dry run can plan for it. No message carries such an ID.
const pendingLabelPrefix = "pending:"

// LabelRef names a label by both its Gmail ID and its name.
type LabelRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (l LabelRef) pending() bool {
	return strings.HasPrefix(l.ID, pendingLabelPrefix)
}

// Describe returns a human-readable form of adding (add true) or removing
// the label.
func Describe(l LabelRef, add bool) string {
	type verbs struct{ add, remove string }
	system := map[string]verbs{
		labelIDInbox:     {"move to inbox", "archive"},
		labelIDUnread:    {"mark as unread", "mark as read"},
		labelIDStarred:   {"star", "unstar"},
		labelIDImportant: {"mark as important", "mark as not important"},
	}
	if v, ok := system[l.ID]; ok {
		if add {
			return v.add
		}
		return v.remove
	}
	name := l.Name
	if cat, ok := strings.CutPrefix(l.ID, categoryPrefix); ok {
		name = "category " + strings.ToLower(cat)
	} else if l.pending() {
		name += " (new label)"
	}
	if add {
		return "label " + name
	}
	return "remove " + name
}

// DryRunLabelMap returns the label map for planning before apply: the
// mailbox's labels plus a pending entry for each label a filter adds that
// does not exist yet.
func DryRunLabelMap(labels label.Labels, fs filter.Filters) api.LabelMap {
	lmap := api.NewLabelMap(labels)
	for _, f := range fs {
		name := f.Action.AddLabel
		if name == "" {
			continue
		}
		if _, ok := lmap.NameToID(name); !ok {
			lmap.AddLabel(pendingLabelPrefix+name, name)
		}
	}
	return lmap
}

// Target is one filter to run against existing mail.
type Target struct {
	Query  string
	Add    []LabelRef
	Remove []LabelRef
	// Skipped lists the filter's actions that are never applied to
	// existing mail, each with the reason.
	Skipped []string
	// MessageIDs are the messages matching Query, set by FindMatches.
	MessageIDs []string
}

// Runnable reports whether the target has any label change to make.
func (t Target) Runnable() bool {
	return len(t.Add)+len(t.Remove) > 0
}

// Actions describes the label changes the target makes.
func (t Target) Actions() []string {
	var res []string
	for _, l := range t.Add {
		res = append(res, Describe(l, true))
	}
	for _, l := range t.Remove {
		res = append(res, Describe(l, false))
	}
	return res
}

// NewTargets turns filters into targets. Every label a filter adds must be in
// lmap.
//
// The label changes come from the same export that creates the filters in
// Gmail, so a backfill does what the filter does to new mail, minus deleting
// and forwarding.
func NewTargets(fs filter.Filters, lmap api.LabelMap) ([]Target, error) {
	gfs, err := api.Export(fs, lmap)
	if err != nil {
		return nil, err
	}
	res := make([]Target, len(fs))
	for i, gf := range gfs {
		t := Target{Query: fs[i].Criteria.ToGmailSearch()}
		for _, id := range gf.Action.AddLabelIds {
			if id == labelIDTrash {
				t.Skipped = append(t.Skipped, "delete: never applied to existing mail")
				continue
			}
			t.Add = append(t.Add, labelRef(id, lmap))
		}
		for _, id := range gf.Action.RemoveLabelIds {
			if id == labelIDSpam {
				t.Skipped = append(t.Skipped, "never mark as spam: Spam is not searched")
				continue
			}
			t.Remove = append(t.Remove, labelRef(id, lmap))
		}
		if gf.Action.Forward != "" {
			t.Skipped = append(t.Skipped,
				fmt.Sprintf("forward to %s: never applied to existing mail", gf.Action.Forward))
		}
		res[i] = t
	}
	return res, nil
}

func labelRef(id string, lmap api.LabelMap) LabelRef {
	name, ok := lmap.IDToName(id)
	if !ok {
		// System labels are not in the map; their ID is their name.
		name = id
	}
	return LabelRef{ID: id, Name: name}
}

// FindMatches sets the MessageIDs of every runnable target.
func FindMatches(ctx context.Context, c *Client, ts []Target) error {
	for i := range ts {
		if !ts[i].Runnable() {
			continue
		}
		ids, err := c.Search(ctx, ts[i].Query)
		if err != nil {
			return err
		}
		ts[i].MessageIDs = ids
	}
	return nil
}

// Change is one batch of label changes: the same labels added to and removed
// from each of its messages.
type Change struct {
	Query      string
	Add        []LabelRef
	Remove     []LabelRef
	MessageIDs []string
}

// TargetPlan is what a backfill changes for one target.
type TargetPlan struct {
	Target  Target
	Changes []Change
	// Unchanged counts matched messages that already look the way the
	// filter would leave them.
	Unchanged int
}

// Changed returns how many messages the target changes.
func (p TargetPlan) Changed() int {
	n := 0
	for _, c := range p.Changes {
		n += len(c.MessageIDs)
	}
	return n
}

// Plan is what a backfill run changes, target by target, in order.
type Plan []TargetPlan

// Empty reports whether the plan changes nothing.
func (p Plan) Empty() bool {
	for _, tp := range p {
		if len(tp.Changes) > 0 {
			return false
		}
	}
	return true
}

// NewPlan works out the exact label changes for each target, so that the run
// log records only what really changes and undo restores only that.
//
// Targets are planned in order against the state earlier targets leave, so a
// message two filters both archive is archived, and logged, once.
func NewPlan(ctx context.Context, c *Client, ts []Target) (Plan, error) {
	type labelState map[string]bool
	// planned holds, per message, label states set by earlier targets.
	planned := map[string]labelState{}

	var res Plan
	for _, t := range ts {
		has, err := labelHolders(ctx, c, t)
		if err != nil {
			return nil, err
		}
		hasLabel := func(id string, l LabelRef) bool {
			if v, ok := planned[id][l.ID]; ok {
				return v
			}
			return has[l.ID].Has(id)
		}
		setLabel := func(id string, l LabelRef, v bool) {
			if planned[id] == nil {
				planned[id] = labelState{}
			}
			planned[id][l.ID] = v
		}

		tp := TargetPlan{Target: t}
		groups := map[string]int{}
		for _, id := range t.MessageIDs {
			var add, remove []LabelRef
			for _, l := range t.Add {
				if !hasLabel(id, l) {
					add = append(add, l)
					setLabel(id, l, true)
				}
			}
			for _, l := range t.Remove {
				if hasLabel(id, l) {
					remove = append(remove, l)
					setLabel(id, l, false)
				}
			}
			if len(add)+len(remove) == 0 {
				tp.Unchanged++
				continue
			}
			key := groupKey(add, remove)
			i, ok := groups[key]
			if !ok {
				i = len(tp.Changes)
				groups[key] = i
				tp.Changes = append(tp.Changes, Change{Query: t.Query, Add: add, Remove: remove})
			}
			tp.Changes[i].MessageIDs = append(tp.Changes[i].MessageIDs, id)
		}
		res = append(res, tp)
	}
	return res, nil
}

// labelHolders returns, for each label the target touches, which of its
// matching messages carry that label now.
func labelHolders(ctx context.Context, c *Client, t Target) (map[string]stringset.Set, error) {
	res := map[string]stringset.Set{}
	for _, l := range append(append([]LabelRef{}, t.Add...), t.Remove...) {
		if _, ok := res[l.ID]; ok {
			continue
		}
		if l.pending() {
			res[l.ID] = stringset.New()
			continue
		}
		ids, err := c.Search(ctx, t.Query, l.ID)
		if err != nil {
			return nil, err
		}
		res[l.ID] = stringset.New(ids...)
	}
	return res, nil
}

func groupKey(add, remove []LabelRef) string {
	var b strings.Builder
	for _, l := range add {
		b.WriteString("+" + l.ID + "\n")
	}
	for _, l := range remove {
		b.WriteString("-" + l.ID + "\n")
	}
	return b.String()
}
