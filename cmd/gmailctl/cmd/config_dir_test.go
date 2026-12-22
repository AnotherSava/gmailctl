package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requireSameDir compares by file identity, since the working directory can
// come back under another spelling of the same folder (a macOS /private prefix,
// a Windows short name).
func requireSameDir(t *testing.T, want, got string) {
	t.Helper()
	ws, err := os.Stat(want)
	require.NoError(t, err)
	gs, err := os.Stat(got)
	require.NoError(t, err)
	require.True(t, os.SameFile(ws, gs), "want %s, got %s", want, got)
}

// withCfgDir sets the --config value for one test and restores it after.
func withCfgDir(t *testing.T, v string) {
	t.Helper()
	old := cfgDir
	cfgDir = v
	t.Cleanup(func() { cfgDir = old })
}

func TestWorkingConfigDirFindsConfig(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.jsonnet"), []byte("{}"), 0600))
	t.Chdir(dir)

	got, ok, err := workingConfigDir()
	require.NoError(t, err)
	require.True(t, ok)
	requireSameDir(t, dir, got)
}

func TestWorkingConfigDirWithoutConfig(t *testing.T) {
	t.Chdir(t.TempDir())

	_, ok, err := workingConfigDir()
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestWorkingConfigDirIgnoresConfigFolder(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "config.jsonnet"), 0700))
	t.Chdir(dir)

	_, ok, err := workingConfigDir()
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestInitConfigUsesWorkingDir(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.jsonnet"), []byte("{}"), 0600))
	t.Chdir(dir)
	withCfgDir(t, "")

	initConfig()
	requireSameDir(t, dir, cfgDir)
}

func TestInitConfigFlagWinsOverWorkingDir(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.jsonnet"), []byte("{}"), 0600))
	t.Chdir(dir)
	flagDir := t.TempDir()
	withCfgDir(t, flagDir)

	initConfig()
	assert.Equal(t, flagDir, cfgDir)
}
