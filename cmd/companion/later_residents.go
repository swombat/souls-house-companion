package main

import (
	"fmt"
	"io"
	"path/filepath"

	"flag"

	"github.com/swombat/souls-house-companion/internal/client"
)

// laterResidentsCommand turns on or off what residents added in the house
// after pairing may be given here. The menu bar app runs it too.
func laterResidentsCommand(home string, args []string, out io.Writer) error {
	if len(args) > 0 && isHelpFlag(args[0]) {
		return writeHelp(out, "later-residents")
	}
	if len(args) == 0 || (args[0] != "on" && args[0] != "off" && args[0] != "status") {
		return newUserError("companion later-residents: 'on', 'off' or 'status' required (run 'souls-house-companion help later-residents')", nil)
	}
	flags := flag.NewFlagSet("later-residents", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("state-dir", defaultStateDir(home), "private state directory")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() > 0 {
		return newUserError("companion later-residents: unexpected arguments (run 'souls-house-companion help later-residents')", err)
	}
	absDir, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	state, err := client.Load(absDir)
	if err != nil {
		return err
	}
	if state.Uninstalled {
		return newUserError("companion later-residents: this computer is not paired (run 'souls-house-companion setup' first)", nil)
	}
	allow := state.LaterResidents
	if args[0] != "status" {
		allow = args[0] == "on"
		if allow && len(state.Ceiling.Residents) == 0 {
			return newUserError("companion later-residents: no paired residents in local ceiling; pair this computer first", nil)
		}
		if err := client.SetLaterResidents(absDir, state, allow); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(out, laterResidentsLine(allow))
	return err
}

func laterResidentsLine(allowed bool) string {
	if allowed {
		return "Residents added later: can be given what every paired resident has here"
	}
	return "Residents added later: no commands or folders here (allow with 'souls-house-companion later-residents on')"
}
