// Hush: a desktop viewer for sops-encrypted secrets.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"gioui.org/app"
	"gioui.org/unit"
)

func main() {
	flag.Usage = func() {
		fmt.Fprint(flag.CommandLine.Output(), `Usage: hush [folder]...

Shows the sops files in the folders. They're remembered for next time; with none given,
the ones from last time are used (or chosen in the app). Use "hush ." for the
current folder.
`)
	}
	flag.Parse()
	for _, a := range flag.Args() {
		if fi, err := os.Stat(a); err != nil || !fi.IsDir() {
			fmt.Fprintf(os.Stderr, "hush: %s is not a folder\n", a)
			os.Exit(2)
		}
	}
	// age traces the plugin protocol, PIN replies and keys included, to stderr with this set.
	os.Unsetenv("AGEDEBUG")
	app.ID = "rip.alfred.hush" // reverse of hush.alfred.rip; names the desktop file and icon
	go func() {
		w := new(app.Window)
		w.Option(app.Title("Hush"), app.Size(unit.Dp(1280), unit.Dp(820)), app.MinSize(unit.Dp(900), unit.Dp(560)))
		u := newUI(w.Invalidate, flag.Args())
		u.s.Watch(2*time.Second, u.reloadedFromDisk)
		if err := u.run(w); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	}()
	app.Main()
}
