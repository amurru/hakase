package config

import (
	"log"
	"os"
	"path/filepath"
)

// isUserConfigPath reports whether path is the user-level
// <HAKASE_HOME>/config.json file that the server owns. Project-scoped
// ./config.json is deliberately excluded on load because it may be a
// checked-in repository file shared by the project.
func isUserConfigPath(path string) bool {
	home := HakaseHome()
	if home == "" {
		return false
	}
	userCfg, err := filepath.Abs(filepath.Join(home, "config.json"))
	if err != nil {
		return false
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	return filepath.Clean(target) == filepath.Clean(userCfg)
}

// tightenUserConfigMode removes group/other (and owner-exec) permission bits
// from an existing user-level config file before it is loaded, restoring 0600
// when a user's manual hardening was lost or an old file was created
// world-readable. Project-scoped config files are left untouched on load (a
// web save still replaces them 0600 via the atomic writer).
func tightenUserConfigMode(path string) {
	if !isUserConfigPath(path) {
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	if info.Mode().Perm()&^os.FileMode(0o600) == 0 {
		return
	}
	if err := os.Chmod(path, 0o600); err != nil {
		log.Printf("config: warning: could not tighten permissions on %s: %v", path, err)
	}
}
