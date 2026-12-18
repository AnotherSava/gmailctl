package localcred

import (
	"io"
	"os"
	"path"
	"testing"

	"github.com/stretchr/testify/require"
)

func readSecret(t *testing.T, p string) (string, error) {
	t.Helper()
	r, err := openSecret(p)
	if err != nil {
		return "", err
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	require.Nil(t, err)
	return string(b), nil
}

func TestOpenSecretFromFile(t *testing.T) {
	p := tokenPath(t.TempDir())
	require.Nil(t, os.WriteFile(p, []byte("from file"), 0600))

	got, err := readSecret(t, p)
	require.Nil(t, err)
	require.Equal(t, "from file", got)
	require.False(t, secretMissing(p))
}

func TestOpenSecretFromEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GMAILCTL_CREDENTIALS", "creds")
	t.Setenv("GMAILCTL_TOKEN", "token")
	t.Setenv("GMAILCTL_BACKFILL_TOKEN", "backfill")

	for p, want := range map[string]string{
		credentialsPath(dir):   "creds",
		tokenPath(dir):         "token",
		backfillTokenPath(dir): "backfill",
	} {
		got, err := readSecret(t, p)
		require.Nil(t, err)
		require.Equal(t, want, got)
		require.False(t, secretMissing(p))
	}
}

func TestOpenSecretEnvAndFileConflict(t *testing.T) {
	p := tokenPath(t.TempDir())
	require.Nil(t, os.WriteFile(p, []byte("from file"), 0600))
	t.Setenv("GMAILCTL_TOKEN", "from env")

	_, err := readSecret(t, p)
	require.ErrorContains(t, err, "GMAILCTL_TOKEN is set and")
	require.False(t, signInCanFix(err))
	require.False(t, secretMissing(p))
}

func TestOpenSecretEmptyEnv(t *testing.T) {
	p := tokenPath(t.TempDir())
	t.Setenv("GMAILCTL_TOKEN", "")

	_, err := readSecret(t, p)
	require.ErrorContains(t, err, "GMAILCTL_TOKEN is set but empty")
	require.False(t, signInCanFix(err))
	require.False(t, secretMissing(p))
}

func TestOpenSecretMissing(t *testing.T) {
	p := tokenPath(t.TempDir())

	_, err := readSecret(t, p)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.ErrorContains(t, err, "(or set GMAILCTL_TOKEN)")
	require.True(t, signInCanFix(err))
	require.True(t, secretMissing(p))
}

func TestOpenSecretUnknownFile(t *testing.T) {
	p := path.Join(t.TempDir(), "other.json")
	require.Nil(t, os.WriteFile(p, []byte("{}"), 0600))

	_, err := readSecret(t, p)
	require.ErrorContains(t, err, "is not a credential file")
}
