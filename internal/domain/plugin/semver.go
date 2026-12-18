package plugin

import (
	"strconv"
	"strings"
)

// CompareVersions orders two versions as semantic versions: by their
// numeric parts, a release after its prereleases, and else as strings.
func CompareVersions(a, b string) int {
	ac, ap, _ := strings.Cut(strings.SplitN(a, "+", 2)[0], "-")
	bc, bp, _ := strings.Cut(strings.SplitN(b, "+", 2)[0], "-")
	as, bs := strings.Split(ac, "."), strings.Split(bc, ".")
	for i := range max(len(as), len(bs)) {
		x, y := part(as, i), part(bs, i)
		if c := compareParts(x, y); c != 0 {
			return c
		}
	}
	switch {
	case ap == bp:
		return strings.Compare(a, b)
	case ap == "":
		return 1
	case bp == "":
		return -1
	}
	ps, qs := strings.Split(ap, "."), strings.Split(bp, ".")
	for i := range max(len(ps), len(qs)) {
		if i >= len(ps) {
			return -1
		}
		if i >= len(qs) {
			return 1
		}
		if c := compareParts(ps[i], qs[i]); c != 0 {
			return c
		}
	}
	return 0
}

func part(s []string, i int) string {
	if i < len(s) {
		return s[i]
	}
	return "0"
}

func compareParts(x, y string) int {
	n, errN := strconv.ParseUint(x, 10, 64)
	m, errM := strconv.ParseUint(y, 10, 64)
	switch {
	case errN == nil && errM == nil:
		switch {
		case n < m:
			return -1
		case n > m:
			return 1
		}
		return 0
	case errN == nil:
		return -1
	case errM == nil:
		return 1
	}
	return strings.Compare(x, y)
}
