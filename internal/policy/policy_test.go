package policy

import (
	"reflect"
	"testing"
)

func grant(access Access, execute bool) Policy {
	return Policy{Residents: []Resident{{ID: "mira", Volumes: []Grant{{Volume: "volume-a", Access: access}}, Execute: execute}}}
}

func TestIntersection(t *testing.T) {
	for _, tt := range []struct {
		name              string
		local             Policy
		remote            Policy
		read, write, exec bool
	}{
		{"empty", Policy{}, Policy{}, false, false, false},
		{"read", grant(Read, false), grant(Read, false), true, false, false},
		{"remote cannot widen", grant(Read, false), grant(Write, true), true, false, false},
		{"remote narrows", grant(Write, true), grant(Read, false), true, false, false},
		{"both write", grant(Write, true), grant(Write, true), true, true, true},
		{"revoked remote", grant(Write, true), Policy{}, false, false, false},
		{"revoked local", Policy{}, grant(Write, true), false, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Allows(tt.local, tt.remote, "mira", "volume-a", Read); got != tt.read {
				t.Errorf("read = %v", got)
			}
			if got := Allows(tt.local, tt.remote, "mira", "volume-a", Write); got != tt.write {
				t.Errorf("write = %v", got)
			}
			if got := AllowsExecute(tt.local, tt.remote, "mira"); got != tt.exec {
				t.Errorf("execute = %v", got)
			}
			if Allows(tt.local, tt.remote, "lume", "volume-a", Read) ||
				Allows(tt.local, tt.remote, "mira", "volume-other", Read) ||
				Allows(tt.local, tt.remote, "mira", "volume-a", Access("unknown")) {
				t.Error("ungranted actor/volume/access permitted")
			}
		})
	}
}

func TestMalformedPolicyFailsClosed(t *testing.T) {
	cases := []Policy{
		{Residents: []Resident{{ID: ""}}},
		{Residents: []Resident{{ID: "mira"}, {ID: "mira"}}},
		grant(Access("admin"), true),
		{Residents: []Resident{{ID: "mira", Volumes: []Grant{{Volume: ""}}}}},
		{Residents: []Resident{{ID: "mira", Volumes: []Grant{{Volume: "volume-a", Access: Read}, {Volume: "volume-a", Access: Write}}}}},
	}
	for _, bad := range cases {
		if bad.Validate() == nil {
			t.Fatal("malformed policy accepted")
		}
		for _, pair := range [][2]Policy{{bad, grant(Write, true)}, {grant(Write, true), bad}} {
			if Allows(pair[0], pair[1], "mira", "volume-a", Read) || AllowsExecute(pair[0], pair[1], "mira") {
				t.Fatal("malformed policy permitted access")
			}
		}
	}
}

func TestMoveRequiresSourceWrite(t *testing.T) {
	p := Policy{Residents: []Resident{{ID: "mira", Volumes: []Grant{
		{Volume: "source", Access: Read}, {Volume: "destination", Access: Write},
	}}}}
	if AllowsMove(p, p, "mira", "source", "destination") {
		t.Fatal("move permitted from read-only source")
	}
	if !Allows(p, p, "mira", "source", Read) || !Allows(p, p, "mira", "destination", Write) {
		t.Fatal("copy requirements not permitted")
	}
	p.Residents[0].Volumes[0].Access = Write
	if !AllowsMove(p, p, "mira", "source", "destination") {
		t.Fatal("move with both writes denied")
	}
}

func TestRemoteAllowsBrowser(t *testing.T) {
	p := Policy{Residents: []Resident{
		{ID: "mira", Browser: true},
		{ID: "lume", Desktop: true, Execute: true, Volumes: []Grant{{Volume: "v", Access: Write}}},
	}}
	if !RemoteAllowsBrowser(p, "mira") {
		t.Fatal("granted resident denied")
	}
	if RemoteAllowsBrowser(p, "lume") {
		t.Fatal("desktop/execute/write implied browser")
	}
	if RemoteAllowsBrowser(p, "") || RemoteAllowsBrowser(p, "reed") {
		t.Fatal("ungranted or empty resident allowed")
	}
	if LocalCeilingValid(p) == nil {
		t.Fatal("local ceiling accepted browser=true")
	}
}

// Someone added after pairing gets what every listed resident has, never more.
func TestWithLaterResidents(t *testing.T) {
	row := func(id string, execute bool, grants ...Grant) Resident {
		return Resident{ID: id, Execute: execute, Volumes: grants}
	}
	disk := func(a Access) Grant { return Grant{Volume: "disk", Access: a} }
	other := Grant{Volume: "other", Access: Write}
	house := Policy{Residents: []Resident{row("mira", true, disk(Write)), row("reed", true, disk(Write), other)}}

	for _, tt := range []struct {
		name              string
		local             []Resident
		read, write, exec bool
	}{
		{"one resident with everything", []Resident{row("mira", true, disk(Write))}, true, true, true},
		{"commands off", []Resident{row("mira", false, disk(Write))}, true, true, false},
		{"lowest access wins", []Resident{row("mira", true, disk(Write)), row("lume", true, disk(Read))}, true, false, true},
		{"lowest access wins, other order", []Resident{row("lume", true, disk(Read)), row("mira", true, disk(Write))}, true, false, true},
		{"commands for some only", []Resident{row("mira", true, disk(Write)), row("lume", false, disk(Write))}, true, true, false},
		{"folder for some only", []Resident{row("mira", true, disk(Write)), row("lume", true)}, false, false, true},
		{"refused by name", []Resident{row("mira", true, disk(Write)), row("reed", false)}, false, false, false},
		{"someone else refused", []Resident{row("lume", false), row("mira", true, disk(Write))}, true, true, true},
		{"nobody has anything", []Resident{row("mira", false), row("lume", false)}, false, false, false},
		{"empty ceiling", nil, false, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			local := Policy{Residents: tt.local}
			got := WithLaterResidents(local, house)
			if r := Allows(got, house, "reed", "disk", Read); r != tt.read {
				t.Errorf("read = %v", r)
			}
			if w := Allows(got, house, "reed", "disk", Write); w != tt.write {
				t.Errorf("write = %v", w)
			}
			if e := AllowsExecute(got, house, "reed"); e != tt.exec {
				t.Errorf("execute = %v", e)
			}
			if Allows(got, house, "reed", "other", Read) {
				t.Error("a folder this computer never offered was allowed")
			}
			if !reflect.DeepEqual(local, Policy{Residents: tt.local}) || !reflect.DeepEqual(got.Residents[:len(tt.local)], tt.local) && len(tt.local) > 0 {
				t.Error("listed residents changed")
			}
			if AllowsExecute(got, Policy{Residents: []Resident{row("reed", false)}}, "reed") {
				t.Error("the house's own grant no longer narrows")
			}
		})
	}
}
