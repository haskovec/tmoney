// Package xdg finds the folders of the XDG Base Directory Specification, on
// all platforms. It imports no other package of tmoney, so each one can use it.
package xdg

import (
	"os"
	"path/filepath"
)

// ConfigDir returns the folder of tmoney's own files (config.json, log.txt and
// themes): $XDG_CONFIG_HOME/tmoney, or $HOME/.config/tmoney. The folder can be
// missing.
func ConfigDir() (string, error) {
	base, err := baseDir("XDG_CONFIG_HOME", ".config")
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "tmoney"), nil
}

// CacheHome returns the cache folder of the user: $XDG_CACHE_HOME, or
// $HOME/.cache.
func CacheHome() (string, error) {
	return baseDir("XDG_CACHE_HOME", ".cache")
}

// baseDir returns the folder that the environment variable env names, or the
// folder fallback in the home folder. The specification says to ignore a path
// that is not absolute: it names another folder in each working folder, and a
// quoted "~/.config" names a folder "~" there.
func baseDir(env, fallback string) (string, error) {
	if dir := os.Getenv(env); filepath.IsAbs(dir) {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, fallback), nil
}
