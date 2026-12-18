package main

import (
	"os"
	"path/filepath"
)

// configPaths returns the files chale reads settings from, highest precedence
// first. The first file to define a key wins (see loadDotEnv), so a project
// directory always overrides the user-wide config.
//
// This exists so chale works when installed on PATH and run from anywhere, not
// only from the directory it was built in.
//
//	$CHALE_ENV                      explicit override
//	./.env                          the project you are standing in
//	~/.config/chale/.env            user-wide (XDG_CONFIG_HOME honoured)
func configPaths() []string {
	var paths []string

	if explicit := os.Getenv("CHALE_ENV"); explicit != "" {
		paths = append(paths, explicit)
	}
	paths = append(paths, ".env")

	if dir := userConfigDir(); dir != "" {
		paths = append(paths, filepath.Join(dir, ".env"))
	}
	return paths
}

// userConfigDir returns ~/.config/chale, honouring XDG_CONFIG_HOME.
func userConfigDir() string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "chale")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "chale")
}

// loadConfigFiles reads every candidate in precedence order.
func loadConfigFiles() {
	for _, p := range configPaths() {
		loadDotEnv(p)
	}
}

// configTarget decides where `chale setup` should write. An existing file is
// always reused. Otherwise a project checkout gets ./.env and anywhere else
// gets the user-wide config, so an installed chale configures itself somewhere
// it can actually find later.
func configTarget() string {
	for _, p := range configPaths() {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if inProjectCheckout() {
		return ".env"
	}
	if dir := userConfigDir(); dir != "" {
		return filepath.Join(dir, ".env")
	}
	return ".env"
}

// inProjectCheckout reports whether the working directory is the chale source
// tree, rather than wherever the user happens to be standing.
func inProjectCheckout() bool {
	data, err := os.ReadFile("go.mod")
	if err != nil {
		return false
	}
	return len(data) > 0 && containsLine(string(data), "module github.com/oti-adjei/chale")
}

func containsLine(haystack, needle string) bool {
	for _, line := range splitLines(haystack) {
		if line == needle {
			return true
		}
	}
	return false
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, trimCR(s[start:i]))
			start = i + 1
		}
	}
	out = append(out, trimCR(s[start:]))
	return out
}

func trimCR(s string) string {
	if len(s) > 0 && s[len(s)-1] == '\r' {
		return s[:len(s)-1]
	}
	return s
}
