package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/swombat/souls-house-companion/internal/winres"
)

func main() {
	arch := flag.String("arch", "amd64", "target architecture: amd64 or arm64")
	out := flag.String("out", "", "output .syso path")
	app := flag.String("app", "souls.house.companion", "manifest assemblyIdentity name")
	desc := flag.String("desc", "souls.house companion", "manifest description")
	flag.Parse()
	if *out == "" {
		fmt.Fprintln(os.Stderr, "winrsrc: -out required")
		os.Exit(2)
	}
	ico := winres.RenderMarkICO(winres.MarkRunning, false)
	manifest := winres.DefaultManifest(*app, *desc)
	coff, err := winres.BuildCOFF(*arch, manifest, ico)
	if err != nil {
		fmt.Fprintf(os.Stderr, "winrsrc: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*out, coff, 0644); err != nil {
		fmt.Fprintf(os.Stderr, "winrsrc: %v\n", err)
		os.Exit(1)
	}
}
