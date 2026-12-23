package display

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// VirtualName is the name of the headless output that stands in for an
// output on Hyprland. Only one session controls at a time, and only the
// display it shows follows the view, so one name serves.
const VirtualName = "NSGO-REMOTE"

// virtualRefresh is the headless output's refresh rate in hertz.
const virtualRefresh = 60

// virtualWait bounds how long the compositor may take to add, set or remove
// the headless output.
const virtualWait = 5 * time.Second

// Fits reports whether Follow would give output name a mode of exactly the
// view's pixels.
func (wlrDisplays) Fits(name string, width, height int, scale float64) (bool, error) {
	s, err := open()
	if err != nil {
		return false, err
	}
	defer s.conn.Close()
	h := s.output(name)
	if h == nil {
		return false, fmt.Errorf("display: no output %q is enabled", name)
	}
	modes, _ := candidates(h.modes, h.scale, scale)
	return Fits(modes, h.current.mode(h.scale), width, height, scale), nil
}

// AddVirtual adds a headless output of the view's pixels through Hyprland's
// socket, since wlroots has no protocol that adds outputs, and swaps the
// workspace output name shows onto it, so the desktop draws there at the
// view's size. Removing it, even after a crash, hands the workspace back.
func (d wlrDisplays) AddVirtual(name string, width, height int, scale float64) (string, error) {
	if _, err := hyprSocket(); err != nil {
		return "", err
	}
	if err := d.RemoveVirtual(name, VirtualName); err != nil {
		return "", err
	}
	if err := hyprOK("output create headless " + VirtualName); err != nil {
		return "", err
	}
	if err := waitOutput(VirtualName, true); err != nil {
		d.RemoveVirtual(name, VirtualName)
		return "", err
	}
	if err := d.SetVirtual(VirtualName, width, height, scale); err != nil {
		d.RemoveVirtual(name, VirtualName)
		return "", err
	}
	if err := swapWorkspaces(name, VirtualName); err != nil {
		d.RemoveVirtual(name, VirtualName)
		return "", err
	}
	return VirtualName, nil
}

// SetVirtual gives the headless output a custom mode of the view's pixels,
// at the view's scale or the nearest that divides them into whole logical
// pixels, as Hyprland requires.
func (d wlrDisplays) SetVirtual(vid string, width, height int, scale float64) error {
	mode := Mode{Width: width, Height: height, Scale: WholeScale(width, height, scale), Refresh: virtualRefresh}
	if err := d.Set(vid, mode); err != nil {
		return err
	}
	deadline := time.Now().Add(virtualWait)
	for {
		modes, err := d.Modes()
		if err != nil {
			return err
		}
		if m := modes[vid]; m.Width == width && m.Height == height {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("display: %s kept %+v, not %dx%d", vid, modes[vid], width, height)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// RemoveVirtual swaps the workspace back onto output name and removes the
// headless output; one already gone leaves nothing to do.
func (wlrDisplays) RemoveVirtual(name, vid string) error {
	if vid == "" {
		vid = VirtualName
	}
	if _, err := hyprSocket(); err != nil {
		return nil // not Hyprland, which alone makes them
	}
	if ok, err := listed(vid); err != nil || !ok {
		return err
	}
	if ok, _ := listed(name); ok {
		swapWorkspaces(vid, name)
	}
	if err := hyprOK("output remove " + vid); err != nil {
		return err
	}
	return waitOutput(vid, false)
}

// swapWorkspaces swaps the workspaces outputs a and b show, through
// Hyprland's Lua dispatchers, or its older dispatcher for a configuration
// not in Lua.
func swapWorkspaces(a, b string) error {
	err := hyprOK(fmt.Sprintf("eval hl.dispatch(hl.dsp.workspace.swap_monitors({monitor1=%q, monitor2=%q}))", a, b))
	if err != nil && hyprOK(fmt.Sprintf("dispatch swapactiveworkspaces %s %s", a, b)) == nil {
		err = nil
	}
	return err
}

func listed(name string) (bool, error) {
	modes, err := wlrDisplays{}.Modes()
	if err != nil {
		return false, err
	}
	_, ok := modes[name]
	return ok, nil
}

// waitOutput waits until output name is listed, or no longer is.
func waitOutput(name string, want bool) error {
	deadline := time.Now().Add(virtualWait)
	for {
		ok, err := listed(name)
		if err != nil {
			return err
		}
		if ok == want {
			return nil
		}
		if time.Now().After(deadline) {
			if want {
				return fmt.Errorf("display: the compositor did not add %s", name)
			}
			return fmt.Errorf("display: the compositor did not remove %s", name)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

var errNoHyprland = errors.New("display: virtual displays need Hyprland, whose socket this session lacks")

// hyprSocket returns the path of the Hyprland instance's request socket.
func hyprSocket() (string, error) {
	sig := os.Getenv("HYPRLAND_INSTANCE_SIGNATURE")
	if sig == "" || strings.ContainsRune(sig, '/') {
		return "", errNoHyprland
	}
	for _, dir := range []string{filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "hypr"), "/tmp/hypr"} {
		path := filepath.Join(dir, sig, ".socket.sock")
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	return "", errNoHyprland
}

// hyprOK sends Hyprland request, failing unless it answers ok.
func hyprOK(request string) error {
	reply, err := hyprRequest(request)
	if err != nil {
		return err
	}
	if r := strings.TrimSpace(string(reply)); r != "ok" {
		return fmt.Errorf("display: Hyprland answered %q to %q", r, request)
	}
	return nil
}

// hyprRequest sends Hyprland request and returns its reply.
func hyprRequest(request string) ([]byte, error) {
	path, err := hyprSocket()
	if err != nil {
		return nil, err
	}
	c, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return nil, fmt.Errorf("display: reaching Hyprland: %w", err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(virtualWait))
	if _, err := io.WriteString(c, request); err != nil {
		return nil, fmt.Errorf("display: asking Hyprland: %w", err)
	}
	reply, err := io.ReadAll(c)
	if err != nil {
		return nil, fmt.Errorf("display: asking Hyprland: %w", err)
	}
	return reply, nil
}

// hyprModes fills in the current modes Hyprland leaves out of
// wlr-output-management, as a custom mode's on a headless output.
func (s *outputs) hyprModes() {
	var missing bool
	for _, h := range s.heads {
		missing = missing || h.enabled && h.current == nil
	}
	if !missing {
		return
	}
	reply, err := hyprRequest("j/monitors")
	if err != nil {
		return
	}
	var monitors []struct {
		Name          string
		Width, Height int
		RefreshRate   float64
	}
	if json.Unmarshal(reply, &monitors) != nil {
		return
	}
	for _, h := range s.heads {
		for _, m := range monitors {
			if h.enabled && h.current == nil && m.Name == h.name && m.Width > 0 && m.Height > 0 {
				h.current = &outputMode{width: m.Width, height: m.Height, refresh: int32(math.Round(m.RefreshRate * 1000))}
			}
		}
	}
}
