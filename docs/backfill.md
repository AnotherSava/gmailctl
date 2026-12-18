# Backfill: running filters against existing mail

Gmail applies a filter only to mail that arrives after the filter exists. When
you add or change a rule, the mail already in your mailbox stays as it was.
Backfill closes that gap: `gmailctl apply --backfill` runs each filter the apply
adds against the mail you already have, `gmailctl backfill run` does the same
for filters already in Gmail, and both log every change so a run can be undone.

This is a feature of this fork. Upstream gmailctl leaves it out on purpose,
because it needs access to your messages rather than only to your settings.

## Setup

Backfill reads message labels and changes them, which needs the `gmail.modify`
scope. Plain `apply`, `diff` and `download` keep using `token.json` with the
narrow `gmail.settings.basic` and `gmail.labels` scopes; backfill keeps its own
token in `backfill-token.json` in the config directory, or in the
`GMAILCTL_BACKFILL_TOKEN` environment variable (see
[credentials-in-doppler.md](credentials-in-doppler.md)). Neither ever asks for
the full `https://mail.google.com/` scope.

1. In the Google Cloud project behind your `credentials.json`, open **Google Auth
   Platform** > **Data Access** and add
   `https://www.googleapis.com/auth/gmail.modify` next to the two scopes
   `gmailctl init` asked for.
2. Run any backfill command. The first one prints a sign-in link; authorize it
   in the browser. Google shows an "unverified app" warning for this scope,
   which is expected for an app you made for yourself.

With the app's audience set to **In production**, the token does not expire
after seven days. In **Testing** status it does, and it also stops working when
you revoke gmailctl's access in your Google account. Every backfill command
checks the token before it changes anything, and when Google rejects it, prints
a new sign-in link. `gmailctl init --refresh-expired` renews only `token.json`,
not the backfill token. `gmailctl init --reset` deletes the backfill token file
together with the others.

Run backfill on your own computer. A copy of `backfill-token.json` lets
whoever holds it read and relabel all your mail, so it does not belong in a CI
secret.

## Running a backfill

Preview first. The dry run shows the filter diff, then, for each added filter,
its search query, its actions, how many messages match and how many would
change. It applies nothing, not even the filters:

```
gmailctl apply --backfill-dry-run
```

Then apply with backfill:

```
gmailctl apply --backfill
```

It asks two questions:

1. Whether to apply the filter changes, as plain `apply` does.
2. After the filters are in Gmail, whether to change existing mail, once it has
   shown the same per-filter report as the dry run.

`--yes` answers only the first question. The second is always asked.

A filter that matches more messages than `--backfill-max` (1000 by default)
gets its own question before it is included. Answering no leaves that filter's
mail untouched and carries on with the rest. The filter is already in Gmail by
then, so a later `apply --backfill` will not offer it again; run it with
`gmailctl backfill run` instead. The dry run does not ask: it marks such a
filter as over the cap and leaves it out of the change counts.

A changed filter counts as added, because gmailctl replaces a changed filter
with a new one. Removed filters are not backfilled.

## Running filters already in Gmail

`apply --backfill` sees only the filters in the current diff. A filter applied
without `--backfill`, or one whose backfill you declined or that failed, is in
Gmail from then on, and later diffs do not show it. `gmailctl backfill run`
runs such filters. It reads them from Gmail, not from your configuration file,
so a rule you have edited but not applied runs in its applied form.

Pick the filters with `--query`, which selects every filter whose search
contains the text, ignoring case. Repeat it to pick several. `--all` runs every
filter in Gmail. Preview with `--dry-run` first:

```
gmailctl backfill run --query from:deals@shop.example --dry-run
gmailctl backfill run --query from:deals@shop.example
```

It shows the same per-filter report as `apply --backfill`, applies the same
cap, set with `--max`, and asks before changing any mail.

`--all` runs every filter against the whole mailbox, so it also re-applies
rules to mail you have since moved by hand: a message you moved back to the
inbox is archived again. Read its dry run before running it.

## What a backfill does

A backfill searches for the filter's criteria as a Gmail search, leaving out
Spam and Trash, and applies the filter's actions to every message found:

| Filter action | On existing mail |
|---|---|
| Apply label | Adds the label |
| Archive | Removes the message from the inbox |
| Mark as read | Marks it read |
| Star | Stars it |
| Mark as important, never mark as important | Marks it important or not important |
| Categorize | Adds the category label |
| Delete | Skipped with a warning |
| Forward | Skipped with a warning |
| Never mark as spam | Skipped: Spam is not searched |

It changes only what needs changing. A message that already looks the way the
filter would leave it (labeled and archived, for a filter that does both) is
counted as "already match" and left out of the log, so undo never touches it.
A message that is part of the way there gets only the missing changes, and the
log records only those.

## Undoing a run

Every run writes its changes to `backfill-log.jsonl` in the config directory,
one JSON line per batch of up to 1000 messages. Each line has the run ID, the
time, the filter's search query, the message IDs, and the labels added and
removed. The run ID is printed when the run finishes.

To reverse a run:

```
gmailctl backfill undo <run-id>
```

Undo removes the labels the run added and restores the ones it removed, on
exactly the messages it changed, and logs the reversal as a run of its own. It
asks before changing anything; `--yes` skips the question. A label the run
added that has been deleted since is already gone from every message, so undo
leaves it out and still restores the rest.

A run that stops part way has logged the batches that ran, and its undo
reverses those. An undo that stops part way can be run again; it reverses only
what is left.

## Known limits

- **Narrowing a rule does not restore mail it already changed.** Backfill only
  applies filters. Mail an earlier version of the rule archived stays archived;
  find it with a search and move it back, or undo the earlier run.
- **Editing a rule re-runs it.** The edited filter is new to Gmail, so
  `--backfill` runs it against all matching mail again. A message you moved back
  to the inbox after the first run is archived again.
- **The search covers the whole mailbox except Spam and Trash**, including mail
  you sent and drafts, and it matches messages one by one rather than whole
  conversations.
- **Categorize adds a category label and leaves the old one.** A message
  Gmail had put in another category keeps that category label too.
- **The plan is made before you confirm.** Mail that arrives or changes between
  the report and your answer is not in the run.
