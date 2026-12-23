package host

import (
	"github.com/nsgo-dev/nsgo-remote/internal/folders"
	"github.com/nsgo-dev/nsgo-remote/server"
)

// configureFiles gives cfg the host's clipboard, file and sound settings.
func (h *Host) configureFiles(cfg *server.Config) {
	if h.NoClipboard {
		cfg.Clipboard = nil
	}
	if h.NoAudio {
		cfg.Audio = nil
	}
	if cfg.Files != nil {
		f := *cfg.Files
		cfg.Files = &f
	} else {
		cfg.Files = &server.Files{DropDir: h.DropDir, TempDir: h.TempDir, Adjust: h.AdjustFile}
		if cfg.Files.DropDir == nil {
			cfg.Files.DropDir = folders.Desktop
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

// server returns the host's server once a start or Serve made it.
func (h *Host) server() *server.Server {
	h.initMu.Lock()
	defer h.initMu.Unlock()
	return h.srv
}

// CanSendFiles reports whether a session runs whose client takes files
// sent with SendFiles.
func (h *Host) CanSendFiles() bool {
	srv := h.server()
	return srv != nil && srv.CanSendFiles()
}

// SendFiles sends the local files and folders at paths to the running
// session's client, into its folder of received files, as
// server.Server.SendFiles does. OnTransfer hears its progress.
func (h *Host) SendFiles(paths []string) (uint32, error) {
	srv := h.server()
	if srv == nil {
		return 0, server.ErrNoSession
	}
	return srv.SendFiles(paths)
}

// CancelTransfer stops transfer id of the running session either way.
func (h *Host) CancelTransfer(id uint32) {
	if srv := h.server(); srv != nil {
		srv.CancelTransfer(id)
	}
}

// audioOrNil returns a, or nil when the system's sound cannot be captured,
// which leaves sessions without it.
func audioOrNil(a server.AudioSource, err error) server.AudioSource {
	if err != nil {
		return nil
	}
	return a
}
