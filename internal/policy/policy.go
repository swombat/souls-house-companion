// Package policy intersects independently approved local and remote grants.
// It does not identify volumes or authenticate remote policy updates.
package policy

import "errors"

var ErrDenied = errors.New("operation not permitted")

type Access string

const (
	Read  Access = "read"
	Write Access = "write"
)

// Grant names a volume identity, never a directory prefix. The volume resolver
// must independently validate its identity before using any filesystem handle.
type Grant struct {
	Volume string `json:"volume"`
	Access Access `json:"access"`
}

type Resident struct {
	ID      string  `json:"id"`
	Volumes []Grant `json:"volumes"`
	Execute bool    `json:"execute"`
	// Desktop is house-side only. The local half of desktop authority lives
	// in desktop-scope.json and the timed switch, never in the ceiling, so
	// state.json stays loadable by binaries that predate desktop control.
	Desktop bool `json:"desktop,omitempty"`
	// Browser is house-side only. The local half of browser authority lives
	// in browser-switch.json, never in the ceiling, so state.json stays
	// loadable by binaries that predate browser control.
	Browser bool `json:"browser,omitempty"`
}

const maxResidents = 128

type Policy struct {
	Residents []Resident `json:"residents"`
}

func (p Policy) Validate() error {
	if len(p.Residents) > maxResidents {
		return errors.New("too many residents")
	}
	seen := make(map[string]bool)
	for _, r := range p.Residents {
		if r.ID == "" || len(r.ID) > 128 || seen[r.ID] {
			return errors.New("empty, oversized or duplicate resident")
		}
		seen[r.ID] = true
		if len(r.Volumes) > 128 {
			return errors.New("too many volumes")
		}
		volumes := make(map[string]bool)
		for _, g := range r.Volumes {
			if g.Volume == "" || len(g.Volume) > 1024 || volumes[g.Volume] {
				return errors.New("empty, oversized or duplicate volume")
			}
			volumes[g.Volume] = true
			if g.Access != Read && g.Access != Write {
				return errors.New("unknown access")
			}
		}
	}
	return nil
}

// Allows refuses malformed policies in their entirety, not just malformed rows.
func Allows(local, remote Policy, resident, volume string, access Access) bool {
	if local.Validate() != nil || remote.Validate() != nil || resident == "" || volume == "" {
		return false
	}
	return allowsOne(local, resident, volume, access) && allowsOne(remote, resident, volume, access)
}

func allowsOne(p Policy, resident, volume string, access Access) bool {
	if access != Read && access != Write {
		return false
	}
	for _, r := range p.Residents {
		if r.ID != resident {
			continue
		}
		for _, g := range r.Volumes {
			if g.Volume == volume {
				return g.Access == Write || access == Read
			}
		}
	}
	return false
}

// WithLaterResidents is the ceiling with one row added for each resident the
// house serves here who isn't in it: someone added after this computer was
// paired. They get what every resident in the ceiling already has, and no
// more, so a difference between residents always resolves to less. A resident
// listed with nothing is refused here themselves, and says nothing about the
// others. The house's own grants still apply on top.
//
// This widens nothing for a dishonest house: it could already act as any
// resident in the ceiling. It can't tell someone added since from someone
// taken off the list, so nothing may shorten the list (see Dropped).
func WithLaterResidents(local, house Policy) Policy {
	if len(local.Residents) == 0 || local.Validate() != nil || house.Validate() != nil {
		return local
	}
	listed := make(map[string]bool, len(local.Residents))
	for _, r := range local.Residents {
		listed[r.ID] = true
	}
	shared := sharedByAll(local)
	out := Policy{Residents: append([]Resident(nil), local.Residents...)}
	for _, r := range house.Residents {
		if listed[r.ID] || len(out.Residents) >= maxResidents {
			continue
		}
		out.Residents = append(out.Residents, Resident{ID: r.ID, Volumes: append([]Grant{}, shared.Volumes...), Execute: shared.Execute})
	}
	return out
}

// Dropped lists the residents in from who are missing from to.
func Dropped(from, to Policy) []string {
	kept := make(map[string]bool, len(to.Residents))
	for _, r := range to.Residents {
		kept[r.ID] = true
	}
	var dropped []string
	for _, r := range from.Residents {
		if !kept[r.ID] {
			dropped = append(dropped, r.ID)
		}
	}
	return dropped
}

// sharedByAll is what every resident in p who has anything has: a volume only
// if all have it, at the lowest access any of them has, and execute only if
// all have it.
func sharedByAll(p Policy) Resident {
	var given []Resident
	for _, r := range p.Residents {
		if r.Execute || len(r.Volumes) > 0 {
			given = append(given, r)
		}
	}
	shared := Resident{Volumes: []Grant{}, Execute: len(given) > 0}
	if len(given) == 0 {
		return shared
	}
	for _, r := range given {
		shared.Execute = shared.Execute && r.Execute
	}
	for _, g := range given[0].Volumes {
		access, all := g.Access, true
		for _, r := range given {
			switch {
			case allowsOne(Policy{Residents: []Resident{r}}, r.ID, g.Volume, Write):
			case allowsOne(Policy{Residents: []Resident{r}}, r.ID, g.Volume, Read):
				access = Read
			default:
				all = false
			}
		}
		if all {
			shared.Volumes = append(shared.Volumes, Grant{Volume: g.Volume, Access: access})
		}
	}
	return shared
}

func AllowsExecute(local, remote Policy, resident string) bool {
	if local.Validate() != nil || remote.Validate() != nil || resident == "" {
		return false
	}
	return executes(local, resident) && executes(remote, resident)
}

func executes(p Policy, resident string) bool {
	for _, r := range p.Residents {
		if r.ID == resident {
			return r.Execute
		}
	}
	return false
}

// AllowsMove requires source mutation authority as well as destination write.
// This is intentionally stronger than copy, which only needs source read.
func AllowsMove(local, remote Policy, resident, source, destination string) bool {
	return Allows(local, remote, resident, source, Write) &&
		Allows(local, remote, resident, destination, Write)
}

// RemoteAllowsDesktop reads only the house grant. Desktop is never implied by
// read, write or execute, and never implies them.
func RemoteAllowsDesktop(remote Policy, resident string) bool {
	if remote.Validate() != nil || resident == "" {
		return false
	}
	for _, r := range remote.Residents {
		if r.ID == resident {
			return r.Desktop
		}
	}
	return false
}

// RemoteAllowsBrowser reads only the house grant. Browser is never implied by
// read, write, execute or desktop, and never implies them.
func RemoteAllowsBrowser(remote Policy, resident string) bool {
	if remote.Validate() != nil || resident == "" {
		return false
	}
	for _, r := range remote.Residents {
		if r.ID == resident {
			return r.Browser
		}
	}
	return false
}

// LocalCeilingValid refuses a local ceiling that tries to carry desktop or browser.
func LocalCeilingValid(p Policy) error {
	if err := p.Validate(); err != nil {
		return err
	}
	for _, r := range p.Residents {
		if r.Desktop {
			return errors.New("desktop authority is local scope + switch, not the ceiling")
		}
		if r.Browser {
			return errors.New("browser authority is local switch, not the ceiling")
		}
	}
	return nil
}
