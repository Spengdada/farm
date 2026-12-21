// Package nodeos holds the onboarding defaults that depend only on the target OS.
//
// The add-device flow no longer asks for a machine class (server / PC / workstation):
// the only choice is Windows or Linux, and slots, pools and dispatch strength are
// ordinary settings the user can change while adding or later in device settings.
package nodeos

import (
	"strconv"
	"strings"
)

// Spec is the default onboarding profile for one operating system.
type Spec struct {
	OS     string // windows | linux
	Label  string // interface label
	Prefix string // automatic id prefix (pcN / workN)
	Slots  int    // default task slots
	Dir    string // default managed directory
}

var all = []Spec{
	{OS: "windows", Label: "Windows", Prefix: "pc", Slots: 2, Dir: `D:\farm-work`},
	{OS: "linux", Label: "Linux", Prefix: "work", Slots: 1, Dir: "/var/lib/farm/work"},
}

// All returns the fixed Windows, Linux order used by the wizard.
func All() []Spec { return all }

// Lookup accepts the values the API and CLI use for the target OS.
func Lookup(name string) (Spec, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "windows", "win":
		return all[0], true
	case "linux":
		return all[1], true
	}
	return Spec{}, false
}

// DefaultAlias keeps the device id when the user leaves the display name blank.
func DefaultAlias(_ Spec, id string) string { return id }

// NextID returns the next free id in this OS's prefix series.
func NextID(s Spec, ids []string) string {
	taken := map[string]bool{}
	for _, id := range ids {
		taken[id] = true
	}
	for i := 1; i < 10000; i++ {
		cand := s.Prefix + strconv.Itoa(i)
		if !taken[cand] {
			return cand
		}
	}
	return s.Prefix + strconv.Itoa(len(ids)+1)
}
