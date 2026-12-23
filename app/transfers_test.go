package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-remote/server"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

type noDisplay struct{}

func (noDisplay) Follow(int, int, float64) error { return nil }
func (noDisplay) Restore() error                 { return nil }

// sparseFile is a file of size bytes that takes no room.
func sparseFile(t *testing.T, name string, size int64) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	return path
}

// pickFiles answers the app's file picks with paths.
func pickFiles(app *nsgotest.App, paths ...string) {
	app.PickFiles = func(nsgotest.FilePick) []core.File {
		var files []core.File
		for _, p := range paths {
			files = append(files, core.File{Name: filepath.Base(p), Path: p})
		}
		return files
	}
}

func entries(dir string) []string {
	list, _ := os.ReadDir(dir)
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

func TestSessionSendsAndReceivesFiles(t *testing.T) {
	stateDir(t)
	downloads := filepath.Join(os.Getenv("HOME"), "Downloads")
	drop := t.TempDir()
	srv := server.New(server.Config{Capturer: idleCapturer{}, Encoders: noEncoders{}, Injector: noInjector{}, Display: noDisplay{},
		Files: &server.Files{DropDir: func() (string, error) { return drop, nil }}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app, _ := startSession(t, mac, pipe(func(c net.Conn) { srv.Serve(ctx, c) }))
	app.WaitFor("id:session", wait)

	src := filepath.Join(t.TempDir(), "notes.txt")
	os.WriteFile(src, []byte("notes"), 0o644)
	pickFiles(app, src)
	app.Press("id:send-files")
	until(t, app, "the picked file on the server", func() bool {
		b, _ := os.ReadFile(filepath.Join(drop, "notes.txt"))
		return string(b) == "notes"
	})
	if len(app.FilePicks) != 1 || app.FilePicks[0].Limit == 1 {
		t.Errorf("picks %+v", app.FilePicks)
	}

	id, err := srv.SendFiles([]string{sparseFile(t, "huge.bin", 4<<30)})
	if err != nil {
		t.Fatal(err)
	}
	row := fmt.Sprint("id:transfer:", id)
	app.WaitFor(row, wait)
	until(t, app, "the transfer's name", func() bool { return app.Exists("text:huge.bin") })
	app.Press(fmt.Sprint("id:cancel:", id))
	until(t, app, "the canceled transfer to go", func() bool { return !app.Exists(row) && len(entries(downloads)) == 0 })
}

func TestTraySendsFiles(t *testing.T) {
	address := freeAddress(t)
	app, _ := serverApp(t, serverOn(address))
	downloads := filepath.Join(os.Getenv("HOME"), "Downloads")
	connectClient(t, app, address)
	until(t, app, "a way to send files in the tray", func() bool {
		labels := strings.Join(trayMenu(app), "|")
		app.ClosePopup()
		return strings.Contains(labels, "Send files…")
	})

	src := filepath.Join(t.TempDir(), "notes.txt")
	os.WriteFile(src, []byte("notes"), 0o644)
	pickFiles(app, src)
	choose(app, "Send files…")
	until(t, app, "the file in the client's downloads", func() bool {
		b, _ := os.ReadFile(filepath.Join(downloads, "notes.txt"))
		return string(b) == "notes"
	})

	pickFiles(app, sparseFile(t, "huge.bin", 4<<30))
	choose(app, "Send files…")
	var item string
	until(t, app, "the transfer in the tray", func() bool {
		for _, label := range trayMenu(app) {
			if strings.HasPrefix(label, "Cancel huge.bin (") {
				item = label
			}
		}
		if item == "" {
			app.ClosePopup()
		}
		return item != ""
	})
	app.ChoosePopup(item)
	until(t, app, "the canceled transfer to go", func() bool {
		labels := strings.Join(trayMenu(app), "|")
		app.ClosePopup()
		return !strings.Contains(labels, "huge.bin") && len(entries(downloads)) == 1
	})
}
