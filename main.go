// sops-gui: a desktop viewer for sops-encrypted secrets.
package main

import (
	"log"
	"os"

	"gioui.org/app"
	"gioui.org/unit"
)

func main() {
	app.ID = "dev.sopsgui"
	go func() {
		w := new(app.Window)
		w.Option(app.Title("sops-gui"), app.Size(unit.Dp(1280), unit.Dp(820)), app.MinSize(unit.Dp(900), unit.Dp(560)))
		if err := newUI(w.Invalidate, os.Args[1:]).run(w); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	}()
	app.Main()
}
