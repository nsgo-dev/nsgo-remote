package host

import (
	"os"
	"path/filepath"

	"github.com/oneo-me/nsgo-remote/server"
)

// configureFiles gives cfg the host's clipboard and file settings.
func (h *Host) configureFiles(cfg *server.Config) {
	if h.NoClipboard {
		cfg.Clipboard = nil
	}
	if cfg.Files == nil {
		cfg.Files = &server.Files{DropDir: h.DropDir, TempDir: h.TempDir, Adjust: h.AdjustFile}
		if cfg.Files.DropDir == nil {
			cfg.Files.DropDir = desktopDir
		}
	}
	if h.NoFiles {
		cfg.Files.DropDir = nil
	}
	if h.OnTransfer != nil {
		cfg.OnTransfer = h.OnTransfer
	}
}

// clipboardOrNil returns c, or nil when it could not be reached.
func clipboardOrNil(c server.Clipboard, err error) server.Clipboard {
	if err != nil {
		return nil
	}
	return c
}

// homeDesktop returns the Desktop folder in the home of the user running
// the host.
func homeDesktop() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Desktop"), nil
}
