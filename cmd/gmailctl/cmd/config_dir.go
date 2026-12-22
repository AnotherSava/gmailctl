package cmd

import (
	"os"
	"path"
)

// workingConfigDir returns the current folder when it holds a config.jsonnet,
// so a config kept anywhere, a subfolder of another repository included, is
// found by running gmailctl from that folder. initConfig in root_cmd.go asks
// it after the --config flag and before the home and XDG defaults.
func workingConfigDir() (string, bool, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", false, err
	}
	stat, err := os.Stat(path.Join(dir, "config.jsonnet"))
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	return dir, !stat.IsDir(), nil
}
