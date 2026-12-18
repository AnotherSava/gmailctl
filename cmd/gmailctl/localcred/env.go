package localcred

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

// The credential file names in the config folder. credentialsPath, tokenPath
// and backfillTokenPath build their paths from these, and secretEnvVars keys
// on them.
const (
	credentialsFile   = "credentials.json"
	tokenFile         = "token.json"
	backfillTokenFile = "backfill-token.json"
)

// secretEnvVars names the environment variable that can carry each
// credential file's contents, so a secret manager such as `doppler run` can
// inject them and nothing sits on disk.
var secretEnvVars = map[string]string{
	credentialsFile:   "GMAILCTL_CREDENTIALS",
	tokenFile:         "GMAILCTL_TOKEN",
	backfillTokenFile: "GMAILCTL_BACKFILL_TOKEN",
}

// secretSourceError reports a credential whose variable is set but empty, or
// set while its file also exists. A new sign-in cannot fix either: the
// sign-in writes the file, and the variable stays set for the rest of the run.
type secretSourceError struct{ msg string }

func (e secretSourceError) Error() string { return e.msg }

// signInCanFix reports whether err, from opening a token, is one that a new
// sign-in resolves: a missing, expired or revoked token, and not a
// secretSourceError.
func signInCanFix(err error) bool {
	var e secretSourceError
	return !errors.As(err, &e)
}

// openSecret opens the credential file at p, or reads its contents from the
// matching environment variable when that is set. Having both is an error:
// an authorization flow writes a fresh token to the file, and a stale
// variable would otherwise keep winning without a word.
func openSecret(p string) (io.ReadCloser, error) {
	name, ok := secretEnvVars[path.Base(p)]
	if !ok {
		return nil, fmt.Errorf("%s is not a credential file: add it to secretEnvVars", p)
	}
	value, inEnv := os.LookupEnv(name)
	if !inEnv {
		f, err := os.Open(p)
		if err != nil {
			return nil, fmt.Errorf("%w (or set %s)", err, name)
		}
		return f, nil
	}
	if value == "" {
		return nil, secretSourceError{fmt.Sprintf("%s is set but empty: "+
			"give it a value or remove it", name)}
	}
	if _, err := os.Stat(p); err == nil {
		return nil, secretSourceError{fmt.Sprintf("%s is set and %s also exists: "+
			"keep one of them. After a new sign-in, store the file's contents in %s "+
			"and delete the file", name, p, name)}
	}
	return io.NopCloser(strings.NewReader(value)), nil
}

// secretMissing reports whether the credential at p is absent from both its
// file and its environment variable. It asks openSecret, so the two cannot
// disagree about which source counts.
func secretMissing(p string) bool {
	r, err := openSecret(p)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	_ = r.Close()
	return false
}
