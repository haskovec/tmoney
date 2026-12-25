// Package config provides persistent application settings for TMoney.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
)

// maxRecentFiles is the maximum number of recent files to track.
const maxRecentFiles = 5

// saveEnabled gates Save. It is off until the program turns it on: main does
// that, and a test binary does not, so a test run cannot write to the user's
// real config (for example set LastFile to a temp path that is gone after the
// test). A test that needs the file calls configtest.EnableSave. It is atomic
// because parallel tests can read it while another test changes it.
var saveEnabled atomic.Bool

// SetSaveEnabled turns Save on or off for the process, and returns the
// setting that it replaces.
func SetSaveEnabled(on bool) (previous bool) {
	return saveEnabled.Swap(on)
}

// Config holds TMoney application settings persisted across sessions.
type Config struct {
	DefaultFile string   `json:"default_file,omitempty"`
	RecentFiles []string `json:"recent_files,omitempty"`
	LastFile    string   `json:"last_file,omitempty"`
	// Theme is the ID of the active theme (e.g. "turbo-vision",
	// "default", "light", or a user-installed theme stem). Empty
	// means "use the embedded default" — old config files without
	// this key keep working unchanged.
	Theme string `json:"theme,omitempty"`

	// ShowClosedPositions persists the "View → Show closed positions"
	// toggle. When true, investment views (dashboard cards, register
	// header, portfolio holdings list) include fully-sold securities
	// alongside currently-held ones so total-return numbers reflect the
	// account's full history. Old config files without this key keep the
	// default of false (closed positions hidden).
	ShowClosedPositions bool `json:"show_closed_positions,omitzero"`

	// ChartImages is the "View → Chart images" setting: "auto", "on" or
	// "off" (termimg.ParseMode). Empty or unknown means "auto", so old
	// config files keep working.
	ChartImages string `json:"chart_images,omitempty"`

	// ValueAdjustmentNoticeShown records that the user has already been
	// warned that their pre-existing user category named "Value
	// Adjustment" collides with the system category and will not be
	// excluded from spending reports. Gates that notice to fire once
	// (across sessions) rather than on every launch. Old config files
	// without this key default to false (notice not yet shown).
	ValueAdjustmentNoticeShown bool `json:"value_adjustment_notice_shown,omitzero"`

	// path is the file path where this config is stored (not serialized).
	path string `json:"-"`
}

// Dir returns the configuration directory for TMoney.
// Follows the XDG Base Directory Specification:
//   - If $XDG_CONFIG_HOME is set, uses $XDG_CONFIG_HOME/tmoney
//   - Otherwise, uses $HOME/.config/tmoney (all platforms)
func Dir() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "tmoney"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "tmoney"), nil
}

// Path returns the full path to the config file.
func Path() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "config.json"), nil
}

// Load reads the config from disk. If the file does not exist (first run),
// it returns a zero-value Config with no error.
func Load() (*Config, error) {
	p, err := Path()
	if err != nil {
		return nil, err
	}
	return LoadFrom(p)
}

// LoadFrom reads the config from the specified path. If the file does not
// exist, it returns a zero-value Config with no error.
func LoadFrom(path string) (*Config, error) {
	cfg := &Config{path: path}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, err
	}

	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, err
	}
	cfg.path = path
	return cfg, nil
}

// tempFile is the part of the open temporary file that writeFile uses.
type tempFile interface {
	io.Writer
	Name() string
	Sync() error
	Close() error
}

// createTemp makes the file that writeFile renames to the config file. A var
// so that tests can make a write, the sync or the close fail.
var createTemp = func(dir, pattern string) (tempFile, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// Save writes the config to disk. The file at the config path is either the
// old one or the complete new one, also after a crash or a failed write.
//
// Only the user can read the file, and a folder that Save makes: the config
// names the user's finance files. A file from an older tmoney that others
// could read becomes private at the next save. The permissions of a folder
// that is there do not change.
//
// Save does nothing until SetSaveEnabled turns it on.
func (c *Config) Save() error {
	if !saveEnabled.Load() {
		return nil
	}
	if c.path == "" {
		p, err := Path()
		if err != nil {
			return err
		}
		c.path = p
	}

	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}

	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(followLinks(c.path), append(data, '\n'))
}

// writeFile replaces the file at path with data, through a new file beside
// it. The new file has a name of its own: with one fixed name, two tmoney
// processes that saved at the same time wrote into one file, and the rename
// could give the config a mix of the two.
func writeFile(path string, data []byte) error {
	// A rename would replace a device such as /dev/null, not write to it.
	if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("the config file %s is not a regular file", path)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	f, err := createTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		// The data must be on disk before the rename gives it the name, or a
		// power loss can leave that name on an empty file.
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// maxLinks is the number of links that followLinks follows, so that links
// which point at each other end.
const maxLinks = 40

// followLinks returns the file at the end of the symbolic link at path, or
// path when it is not a link. A user can keep config.json in a dotfiles
// folder through a link: the rename in writeFile must replace that file, not
// the link. The file at the end does not have to exist yet.
func followLinks(path string) string {
	for range maxLinks {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			return real
		}
		target, err := os.Readlink(path)
		if err != nil {
			return path // not a link, or no file
		}
		if !filepath.IsAbs(target) {
			// A relative target starts at the folder that the link is really in.
			dir, err := filepath.EvalSymlinks(filepath.Dir(path))
			if err != nil {
				return path
			}
			target = filepath.Join(dir, target)
		}
		path = target
	}
	return path
}

// AddRecentFile adds a file path to the recent files list.
// It prepends the path, deduplicates, caps at maxRecentFiles, and updates LastFile.
//
// The list keeps absolute paths. A path relative to the working folder (from
// "tmoney -f personal.tdb ..." or a relative path typed in File > Open) names
// another file in the next tmoney, which can start in another folder: a start
// with no file opened LastFile there, and made a new, empty database when the
// working folder had none. The caller expands a leading "~" first
// (db.ExpandHome); config does not know that rule.
//
// An empty path is no file, and is not added: filepath.Abs("") is the working
// folder, which would become the last file.
func (c *Config) AddRecentFile(path string) {
	if path == "" {
		return
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	c.LastFile = path

	// Build new list with this path first
	recent := []string{path}
	for _, f := range c.RecentFiles {
		if f != path {
			recent = append(recent, f)
		}
	}

	// Cap at max
	if len(recent) > maxRecentFiles {
		recent = recent[:maxRecentFiles]
	}

	c.RecentFiles = recent
}

// ResolveDefaultFile returns the best file path to open.
// Priority: LastFile > DefaultFile > "" (caller handles final fallback).
func (c *Config) ResolveDefaultFile() string {
	if c.LastFile != "" {
		return c.LastFile
	}
	if c.DefaultFile != "" {
		return c.DefaultFile
	}
	return ""
}
