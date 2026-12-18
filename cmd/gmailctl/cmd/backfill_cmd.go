package cmd

import (
	"context"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/api/gmail/v1"

	"github.com/mbrt/gmailctl/internal/engine/api"
	papply "github.com/mbrt/gmailctl/internal/engine/apply"
	"github.com/mbrt/gmailctl/internal/engine/backfill"
	exportapi "github.com/mbrt/gmailctl/internal/engine/export/api"
	"github.com/mbrt/gmailctl/internal/engine/filter"
	"github.com/mbrt/gmailctl/internal/errors"
)

// BackfillAPIProvider is implemented by API providers that can authorize
// backfill, which needs the gmail.modify scope.
type BackfillAPIProvider interface {
	// BackfillService returns a Gmail service authorized with gmail.modify.
	BackfillService(ctx context.Context, cfgDir string) (*gmail.Service, error)
}

var (
	applyBackfill       bool
	applyBackfillDryRun bool
	applyBackfillMax    int
	undoYes             bool

	runQueries []string
	runAll     bool
	runDryRun  bool
	runMax     int
)

var backfillCmd = &cobra.Command{
	Use:   "backfill",
	Short: "Manage filter runs against existing mail",
	Long: `Backfill runs filters against mail already in the mailbox.
'gmailctl apply --backfill' runs each filter the apply adds or changes, and
'gmailctl backfill run' runs filters already in Gmail. Every run is logged
in backfill-log.jsonl in the config directory.`,
}

var backfillRunCmd = &cobra.Command{
	Use:   "run",
	Short: "Run filters already in Gmail against existing mail",
	Long: `The run command runs filters that are already in Gmail against the
mail already in the mailbox, such as a filter applied without --backfill.
It reads the filters from Gmail, not from the configuration file.

Select filters with --query, which matches text in a filter's search, or
run every filter with --all. It shows what would change and asks before
changing anything.`,
	Args: cobra.NoArgs,
	Run: func(*cobra.Command, []string) {
		if err := backfillExisting(runQueries, runAll, runDryRun, runMax); err != nil {
			fatal(err)
		}
	},
}

var backfillUndoCmd = &cobra.Command{
	Use:   "undo <run-id>",
	Short: "Reverse the label changes of a backfill run",
	Long: `The undo command reverses exactly the label changes a backfill run
recorded in its log. A message the run did not change is not touched.`,
	Args: cobra.ExactArgs(1),
	Run: func(_ *cobra.Command, args []string) {
		if err := undoBackfill(args[0], !undoYes); err != nil {
			fatal(err)
		}
	},
}

func init() {
	rootCmd.AddCommand(backfillCmd)
	backfillCmd.AddCommand(backfillUndoCmd)
	backfillCmd.AddCommand(backfillRunCmd)
	backfillRunCmd.Flags().StringArrayVarP(&runQueries, "query", "q", nil,
		"run the filters whose search contains this text, ignoring case (repeatable)")
	backfillRunCmd.Flags().BoolVar(&runAll, "all", false, "run every filter in Gmail")
	backfillRunCmd.Flags().BoolVar(&runDryRun, "dry-run", false,
		"show what would change, without changing anything")
	backfillRunCmd.Flags().IntVar(&runMax, "max", 1000,
		"ask before running a filter that matches more messages than this")
	backfillRunCmd.MarkFlagsOneRequired("query", "all")
	backfillRunCmd.MarkFlagsMutuallyExclusive("query", "all")
	backfillUndoCmd.Flags().BoolVarP(&undoYes, "yes", "y", false, "don't ask for confirmation, just undo")

	applyCmd.Flags().BoolVar(&applyBackfill, "backfill", false,
		"after applying, run added and changed filters against existing mail")
	applyCmd.Flags().BoolVar(&applyBackfillDryRun, "backfill-dry-run", false,
		"show what --backfill would change, without applying anything")
	applyCmd.Flags().IntVar(&applyBackfillMax, "backfill-max", 1000,
		"ask before backfilling a filter that matches more messages than this")
	applyCmd.MarkFlagsMutuallyExclusive("backfill", "backfill-dry-run")
}

func backfillLog() *backfill.Log {
	return backfill.NewLog(path.Join(cfgDir, "backfill-log.jsonl"))
}

func openBackfill() (*backfill.Client, error) {
	p, ok := APIProvider.(BackfillAPIProvider)
	if !ok {
		return nil, errors.New("this gmailctl build cannot authorize backfill")
	}
	svc, err := p.BackfillService(context.Background(), cfgDir)
	if err != nil {
		return nil, fmt.Errorf("authorizing backfill: %w", err)
	}
	return backfill.NewClient(svc), nil
}

// backfillDryRun reports what 'apply --backfill' would change, before
// anything is applied. Labels the apply would create are planned as new.
func backfillDryRun(diff papply.ConfigDiff, upstream papply.GmailConfig) error {
	c, err := openBackfill()
	if err != nil {
		return err
	}
	added := diff.FiltersDiff.Added
	lmap := backfill.DryRunLabelMap(upstream.Labels, added)
	return runBackfill(c, added, lmap, true, applyBackfillMax)
}

// openBackfillIfRequested authorizes backfill when --backfill is set, and
// returns nil otherwise.
func openBackfillIfRequested() (*backfill.Client, error) {
	if !applyBackfill {
		return nil, nil
	}
	return openBackfill()
}

// backfillAfterApply runs the filters the apply just created against
// existing mail. It does nothing when c is nil, that is without --backfill.
func backfillAfterApply(c *backfill.Client, gmailapi *api.GmailAPI, added filter.Filters) error {
	if c == nil {
		return nil
	}
	// Re-read labels: the apply may have created some.
	labels, err := gmailapi.ListLabels()
	if err != nil {
		return fmt.Errorf("listing labels: %w", err)
	}
	return runBackfill(c, added, exportapi.NewLabelMap(labels), false, applyBackfillMax)
}

// backfillExisting runs filters already in Gmail: every one when all is set,
// otherwise those whose search contains one of queries.
func backfillExisting(queries []string, all, dryRun bool, limit int) error {
	gmailapi, err := openAPI()
	if err != nil {
		return configurationError(fmt.Errorf("cannot connect to Gmail: %w", err))
	}
	upstream, err := upstreamConfig(gmailapi)
	if err != nil {
		return err
	}
	fs := upstream.Filters
	if len(fs) == 0 {
		return errors.New("Gmail has no filters")
	}
	if !all {
		fs = filtersMatching(fs, queries)
		if len(fs) == 0 {
			return errors.New("no filter in Gmail has a search containing the given text")
		}
	}
	c, err := openBackfill()
	if err != nil {
		return err
	}
	return runBackfill(c, fs, exportapi.NewLabelMap(upstream.Labels), dryRun, limit)
}

func filtersMatching(fs filter.Filters, queries []string) filter.Filters {
	var res filter.Filters
	for _, f := range fs {
		search := strings.ToLower(f.Criteria.ToGmailSearch())
		for _, q := range queries {
			if strings.Contains(search, strings.ToLower(q)) {
				res = append(res, f)
				break
			}
		}
	}
	return res
}

// runBackfill runs fs against existing mail, asking before including a
// filter that matches more than limit messages.
func runBackfill(c *backfill.Client, fs filter.Filters, lmap exportapi.LabelMap, dryRun bool, limit int) error {
	ctx := context.Background()
	if len(fs) == 0 {
		fmt.Println("\nBackfill: no added or changed filters.")
		return nil
	}

	targets, err := backfill.NewTargets(fs, lmap)
	if err != nil {
		return fmt.Errorf("preparing backfill: %w", err)
	}
	fmt.Printf("\nBackfill: searching existing mail for %d filter(s)...\n", len(targets))
	if err := backfill.FindMatches(ctx, c, targets); err != nil {
		return err
	}

	included := selectTargets(targets, dryRun, limit)
	if len(included) == 0 {
		fmt.Println("\nBackfill: nothing to change.")
		return nil
	}

	plan, err := backfill.NewPlan(ctx, c, included)
	if err != nil {
		return err
	}
	return confirmAndExecute(ctx, c, plan, dryRun)
}

// selectTargets prints each target and returns those to plan: the ones with
// matches, leaving out the ones over the cap that the user declines.
func selectTargets(targets []backfill.Target, dryRun bool, limit int) []backfill.Target {
	var included []backfill.Target
	for i, t := range targets {
		fmt.Printf("\n[%d] %s\n", i+1, t.Query)
		if actions := t.Actions(); len(actions) > 0 {
			fmt.Printf("    actions: %s\n", strings.Join(actions, ", "))
		}
		for _, s := range t.Skipped {
			fmt.Printf("    skipped: %s\n", s)
		}
		if !t.Runnable() {
			fmt.Println("    nothing to run against existing mail")
			continue
		}
		fmt.Printf("    matches: %d message(s)\n", len(t.MessageIDs))
		if len(t.MessageIDs) == 0 {
			continue
		}
		if len(t.MessageIDs) > limit {
			if dryRun {
				fmt.Printf("    over the cap of %d: a real run asks before including this filter\n", limit)
				continue
			}
			fmt.Printf("    That is over the cap of %d. A filter left out now can run later with 'gmailctl backfill run'.\n", limit)
			if !askYN(stdin, os.Stdout, "    Include this filter?") {
				continue
			}
		}
		included = append(included, t)
	}
	return included
}

func confirmAndExecute(ctx context.Context, c *backfill.Client, plan backfill.Plan, dryRun bool) error {
	fmt.Println("\nBackfill changes:")
	for _, tp := range plan {
		fmt.Printf("  %s\n    %s\n", tp.Target.Query, describeTargetPlan(tp))
	}
	if plan.Empty() {
		fmt.Println("\nBackfill: existing mail already matches; nothing to change.")
		return nil
	}
	if dryRun {
		fmt.Println("\nDry run: nothing has been changed.")
		return nil
	}
	if !askYN(stdin, os.Stdout, "\nApply these changes to existing mail?") {
		fmt.Println("Backfill skipped. 'gmailctl backfill run' can run these filters later.")
		return nil
	}

	runID, err := backfill.Execute(ctx, c, plan, backfillLog(), time.Now())
	if err != nil {
		if runID != "" {
			return errors.WithDetails(fmt.Errorf("backfill run %s stopped part way: %w", runID, err),
				fmt.Sprintf("The changes made so far are logged; 'gmailctl backfill undo %s' reverses them.", runID))
		}
		return err
	}
	fmt.Printf("Backfill run %s done. To reverse it: gmailctl backfill undo %s\n", runID, runID)
	return nil
}

func describeTargetPlan(tp backfill.TargetPlan) string {
	if tp.Changed() == 0 {
		return fmt.Sprintf("no changes (%d message(s) already match)", tp.Unchanged)
	}
	batches := make([]labelBatch, len(tp.Changes))
	for i, c := range tp.Changes {
		batches[i] = labelBatch{c.Add, c.Remove, len(c.MessageIDs)}
	}
	return fmt.Sprintf("%d message(s) change: %s; %d already match",
		tp.Changed(), countChanges(batches), tp.Unchanged)
}

// labelBatch is a set of messages that got the same label changes.
type labelBatch struct {
	add, remove []backfill.LabelRef
	messages    int
}

// countChanges sums, per label change, the messages it applies to, keeping
// the order in which the changes first appear.
func countChanges(batches []labelBatch) string {
	var order []string
	counts := map[string]int{}
	note := func(l backfill.LabelRef, add bool, n int) {
		d := backfill.Describe(l, add)
		if _, ok := counts[d]; !ok {
			order = append(order, d)
		}
		counts[d] += n
	}
	for _, b := range batches {
		for _, l := range b.add {
			note(l, true, b.messages)
		}
		for _, l := range b.remove {
			note(l, false, b.messages)
		}
	}
	parts := make([]string, len(order))
	for i, d := range order {
		parts[i] = fmt.Sprintf("%s %d", d, counts[d])
	}
	return strings.Join(parts, ", ")
}

func undoBackfill(runID string, interactive bool) error {
	log := backfillLog()
	entries, err := backfill.RunEntries(log, runID)
	if err != nil {
		return err
	}
	// Undo reverses each change: what the run added is removed.
	batches := make([]labelBatch, len(entries))
	for i, e := range entries {
		batches[i] = labelBatch{e.Removed, e.Added, len(e.MessageIDs)}
	}
	fmt.Printf("Undoing backfill run %s: %s\n", runID, countChanges(batches))
	if interactive && !askYN(stdin, os.Stdout, "Do you want to undo it?") {
		return nil
	}

	c, err := openBackfill()
	if err != nil {
		return err
	}
	undoID, err := backfill.Undo(context.Background(), c, log, entries, time.Now())
	if err != nil {
		if undoID != "" {
			return errors.WithDetails(fmt.Errorf("undo stopped part way: %w", err),
				fmt.Sprintf("Run 'gmailctl backfill undo %s' again to reverse the rest.", runID))
		}
		return err
	}
	fmt.Printf("Run %s undone, logged as run %s.\n", runID, undoID)
	return nil
}
