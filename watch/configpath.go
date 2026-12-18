package main

import (
	"os"
	"path/filepath"
)

// configPaths mirrors the chale binary's settings lookup so a single config
// file serves both. Highest precedence first; the first file to define a key
// wins.
func configPaths() []string {
	var paths []string
	if explicit := os.Getenv("CHALE_ENV"); explicit != "" {
		paths = append(paths, explicit)
	}
	// ../.env covers running the binary from inside watch/ during development.
	paths = append(paths, ".env", filepath.Join("..", ".env"))

	if dir := userConfigDir(); dir != "" {
		paths = append(paths, filepath.Join(dir, ".env"))
	}
	return paths
}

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
