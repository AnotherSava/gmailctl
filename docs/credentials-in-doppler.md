# Keeping credentials in Doppler

With the OAuth client and tokens in Doppler, nothing that can read or relabel
your mail sits in the config folder, and one sign-in serves every machine.
gmailctl reads each credential from an environment variable when it is set,
and from its file in the config folder otherwise:

| Variable                  | Replaces              |
|---------------------------|-----------------------|
| `GMAILCTL_CREDENTIALS`    | `credentials.json`    |
| `GMAILCTL_TOKEN`          | `token.json`          |
| `GMAILCTL_BACKFILL_TOKEN` | `backfill-token.json` |

Keep each credential in one place. When a variable is set and its file also
exists, gmailctl stops with an error: the file is usually a new sign-in that
Doppler has not caught up with.

## Running gmailctl

Run gmailctl from the config folder under `doppler run`, which sets the
variables for that one command:

```bash
cd path/to/your/config-folder
doppler run -- gmailctl diff
```

The config folder can be anywhere, a subfolder of another repository included:
gmailctl uses the current folder when it holds a `config.jsonnet`, and falls
back to `~/.gmailctl` or the XDG folder only when it does not. The credential
files, `backfill-log.jsonl` and `gmailctl backfill undo` all follow that folder,
so run every command from the same one.

Doppler finds the project and config through the folder's binding, which
`doppler setup --no-interactive` creates once per machine from the
`doppler.yaml` in your config repository. It also needs a CLI login whose scope
covers the folder; outside every scope it fails with `you must provide a
token`. To log in for the config folder alone, from that folder:

```bash
doppler login --scope "$PWD"
```

## Setting up another machine

1. Clone this fork and run `go install ./cmd/gmailctl`.
2. [Install the Doppler CLI](https://docs.doppler.com/docs/install-cli).
3. Clone your config repository to any folder.
4. In the folder holding `config.jsonnet`, run `doppler login --scope "$PWD"`,
   the login described above, unless a broader login already covers it.
5. In the same folder, run `doppler setup --no-interactive`, then
   `doppler run -- gmailctl diff`. An empty diff confirms that both the
   credentials and the config work.

## After a new sign-in

A sign-in through the browser writes the token to a file in the config folder:
`gmailctl init` and `gmailctl init --refresh-expired` do this, and so does a
backfill command when the backfill token is missing or Google rejects it. Move
the file into Doppler and delete it. While the token's variable is set, the file
conflicts with it: a sign-in that replaces a rejected token stops on the
conflict above as soon as it has saved the file, and so does every later
command until the file is gone. For the backfill token, from the config folder:

```bash
printf '%s' "$(cat backfill-token.json)" \
  | doppler secrets set GMAILCTL_BACKFILL_TOKEN --silent
rm backfill-token.json
```

Use `GMAILCTL_TOKEN` and `token.json` the same way for the filter token.

The `--reset` flag of `gmailctl init` deletes only the files in the config
folder. A credential held in Doppler stays there until you delete it with
`doppler secrets delete`.
