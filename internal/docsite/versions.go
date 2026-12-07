package docsite

import (
	"slices"
	"strings"
)

// Labels of the version menu and the footer (R-DC6, R-DC8).
const (
	thisServer  = "This server"
	devVersion  = "dev"
	allVersions = "All versions"
)

// menu is the version menu: the label of what is being read, then where the other versions are.
type menu struct {
	Label   string
	Entries []menuEntry
}

// menuEntry is one line of the menu. Current marks the version being read.
type menuEntry struct {
	Text, URL string
	Current   bool
}

// releases are the tags that have a release page in the sources, newest first. The unreleased page
// is none.
func (s *source) releases() []string {
	var tags []string
	for _, p := range s.pages {
		if p.front.kind == typeRelease && p.front.version != unreleased {
			tags = append(tags, p.front.version)
		}
	}
	return Releases(tags)
}

// Releases returns those of names that are release tags, vMAJOR.MINOR.PATCH with an optional
// prerelease, newest first: the order of the version menu. osdocs versions lists the directories
// of a published tree with it. names is left as it is.
func Releases(names []string) []string {
	var tags []string
	for _, name := range names {
		if releaseRE.MatchString(name) {
			tags = append(tags, name)
		}
	}
	slices.SortFunc(tags, func(a, b string) int { return compareVersions(b, a) })
	return tags
}

// label decides what the menu and the footer call this build, and whether the pages carry the
// development banner. The embedded site never says a version (R-DC8). A published one is named by
// its version, "dev" when there is none; a release tag must have its release page, and any other
// label has none, so its pages carry the banner.
func (o *options) label(version string, tags []string) error {
	if o.mode == ModeEmbedded {
		o.name = thisServer
		return nil
	}
	o.name = version
	if o.name == "" {
		o.name = devVersion
	}
	o.banner = !slices.Contains(tags, o.name)
	if o.banner && releaseRE.MatchString(o.name) {
		return refuse("releases/"+o.name+".md", 1, "the version %s has no release page", o.name)
	}
	return nil
}

// menu is the version menu of a page: every release, newest first, then dev, then the list of all
// versions. The embedded site links the published one; a published version links its siblings,
// which are directories beside its root. to maps a path relative to the root to the page's URL.
func (o *options) menu(tags []string, to func(string) string) menu {
	m := menu{Label: o.name}
	link := func(text, dir string) {
		if o.mode == ModeEmbedded {
			m.Entries = append(m.Entries, menuEntry{Text: text, URL: o.pagesURL + dir})
			return
		}
		m.Entries = append(m.Entries, menuEntry{Text: text, URL: to("../" + dir), Current: text == o.name})
	}
	for _, tag := range tags {
		link(tag, tag+"/")
	}
	link(devVersion, devVersion+"/")
	link(allVersions, "")
	return m
}

// compareVersions orders two release tags as semantic versions: positive when a is the newer. A
// release is newer than its prereleases. Two tags that are the same version (a leading zero) are
// ordered by their text, so the order is total.
func compareVersions(a, b string) int {
	an, ap := splitVersion(a)
	bn, bp := splitVersion(b)
	for i := 0; i < len(an) && i < len(bn); i++ {
		if c := compareNumbers(an[i], bn[i]); c != 0 {
			return c
		}
	}
	if c := comparePrereleases(ap, bp); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

// splitVersion splits vMAJOR.MINOR.PATCH[-PRE] into its three numbers and its prerelease.
func splitVersion(tag string) (numbers []string, pre string) {
	core, pre, _ := strings.Cut(strings.TrimPrefix(tag, "v"), "-")
	return strings.Split(core, "."), pre
}

// compareNumbers compares two runs of digits of any length as numbers.
func compareNumbers(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

// comparePrereleases compares two prereleases by their dot-separated identifiers: none is the
// newest; numbers compare as numbers and come before words; a longer list is newer than its prefix.
func comparePrereleases(a, b string) int {
	switch {
	case a == b:
		return 0
	case a == "":
		return 1
	case b == "":
		return -1
	}
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		an, bn := isNumber(as[i]), isNumber(bs[i])
		c := strings.Compare(as[i], bs[i])
		switch {
		case an && bn:
			c = compareNumbers(as[i], bs[i])
		case an:
			c = -1
		case bn:
			c = 1
		}
		if c != 0 {
			return c
		}
	}
	return len(as) - len(bs)
}

// isNumber reports whether s is one or more digits.
func isNumber(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}
