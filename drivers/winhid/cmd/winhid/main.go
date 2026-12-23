// Command winhid installs, removes or reports NSGo Remote's HID driver on
// this machine, from an elevated administrator's prompt:
//
//	winhid install | uninstall | status
package main

import (
	"fmt"
	"os"

	"github.com/nsgo-dev/nsgo-remote/drivers/winhid"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: winhid install | uninstall | status")
		os.Exit(2)
	}
	var reboot bool
	var err error
	switch os.Args[1] {
	case "install":
		reboot, err = winhid.Install()
	case "uninstall":
		reboot, err = winhid.Uninstall()
	case "status":
	default:
		fmt.Fprintln(os.Stderr, "usage: winhid install | uninstall | status")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if reboot {
		fmt.Println("restart Windows to finish")
	}
	state, err := winhid.Status()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("installed=%v started=%v problem=%d inf=%s\n", state.Installed, state.Started, state.Problem, state.InfName)
}
