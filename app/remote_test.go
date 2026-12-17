package main

import (
	"image"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-media/codec"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestRemote connects to the server at the address NSGO_REMOTE_ADDRESS
// names, and waits for the server's picture through NSGo Media's decoder,
// in the session window on desktops and on the whole screen elsewhere.
func TestRemote(t *testing.T) {
	caps, err := codec.Decoders()
	t.Logf("decoders %+v, %v", caps, err)
	startRemote(t)
}

// TestRemoteInput, on an iPhone or its simulator, types NSGO_REMOTE_TEXT,
// "nsgo remote" when unset, through the software keyboard into the
// server's focused window, and taps the middle of the picture, keeping the
// keyboard up.
func TestRemoteInput(t *testing.T) {
	if runtime.GOOS != "ios" {
		t.Skip("the software keyboard and touches are an iPhone's")
	}
	text := os.Getenv("NSGO_REMOTE_TEXT")
	if text == "" {
		text = "nsgo remote"
	}
	app, picture := startRemote(t)
	typing := func() bool { return app.Find("id:keyboard").Props.Selected }
	app.Press("id:keyboard")
	app.WaitUntil(5*time.Second, typing)
	app.Type("id:type", text)
	f := picture.Frame
	app.PressAt("id:session", core.Point{X: f.Origin.X + f.Size.Width/2, Y: f.Origin.Y + f.Size.Height/2})
	app.Screenshot("tapped")
	if !typing() {
		t.Fatal("a tap on the picture put the keyboard away")
	}
}

// startRemote shows the session of the server NSGO_REMOTE_ADDRESS names
// until its picture shows.
func startRemote(t *testing.T) (*nsgotest.App, *nsgotest.View) {
	c := Connection{ID: "remote", Name: "Remote", Address: os.Getenv("NSGO_REMOTE_ADDRESS")}
	if c.Address == "" {
		t.Skip("set NSGO_REMOTE_ADDRESS to connect to a server")
	}
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		if desktop.IsAvailable(cx) {
			return SessionWindow(cx, c)
		}
		return MobileSession(cx, c, func() {})
	}, nsgotest.Size(1280, 800))
	app.WaitFor("id:session", 20*time.Second)
	var picture *nsgotest.View
	app.WaitUntil(20*time.Second, func() bool {
		// A GPU picture commits nothing as it draws, so frames need steps.
		app.Advance(16 * time.Millisecond)
		// On the GPU, the picture shows once its view has more than black.
		if app.Exists("id:session-gpu") {
			if img, err := app.GPUReadPixels("id:session-gpu"); err == nil && !black(img) {
				picture = app.Find("id:session-gpu")
				return true
			}
		}
		for _, v := range app.Query("id:session >> role:image") {
			if v.Kind == nsgotest.KindImage && v.Image.Source.Version > 0 {
				picture = v
				return true
			}
		}
		return app.Exists("id:why")
	})
	if picture == nil {
		t.Fatalf("the session ended: %s", app.Find("id:why").Text)
	}
	// A target's views carry no pixels: the picture's frame says it shows.
	switch px := picture.Image.Source.Pixels; {
	case picture.Kind != nsgotest.KindImage:
		t.Logf("picture drawn on the GPU at %+v", picture.Frame)
	case px != nil:
		t.Logf("picture %dx%d, frame %d", px.Bounds().Dx(), px.Bounds().Dy(), picture.Image.Source.Version)
	default:
		t.Logf("picture shown at %+v, frame %d", picture.Frame, picture.Image.Source.Version)
	}
	app.Screenshot("remote")
	return app, picture
}

// black reports whether img is black at the points of a 9×9 grid.
func black(img *image.RGBA) bool {
	b := img.Bounds()
	for i := 1; i < 10; i++ {
		for j := 1; j < 10; j++ {
			if c := img.RGBAAt(b.Min.X+b.Dx()*i/10, b.Min.Y+b.Dy()*j/10); c.R|c.G|c.B != 0 {
				return false
			}
		}
	}
	return true
}
