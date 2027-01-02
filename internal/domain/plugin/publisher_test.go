package plugin

import (
	"strings"
	"testing"
)

func TestReservedNames(t *testing.T) {
	m, err := MarketSettings{ReservedWords: []string{" AHA ", "官方", "AHA", ""}}.Settle()
	if err != nil || len(m.ReservedWords) != 2 {
		t.Fatalf("%+v %v", m, err)
	}
	official := []string{"Meeting Minutes", "Straße"}
	for _, bad := range []string{
		"AHA", "aha helper", "A.H.A tools", "ＡＨＡ", "a h a", "A\u200bHA", "𝐀𝐇𝐀", "[官]方 技能", "meeting-minutes", "MEETINGMINUTES", "Meeting  Minutes!", "STRASSE",
	} {
		if m.Reserved(bad, official) == "" {
			t.Errorf("%q passes", bad)
		}
	}
	for _, ok := range []string{"Ah", "Minutes of a meeting", "Meeting Minutes 2", "官员", "学术助手"} {
		if why := m.Reserved(ok, official); why != "" {
			t.Errorf("%q: %s", ok, why)
		}
	}
	if (MarketSettings{}).Reserved("AHA", nil) != "" {
		t.Error("nothing is reserved by default")
	}
}

func TestSettle(t *testing.T) {
	m, err := MarketSettings{}.Settle()
	if err != nil || m.Open || m.MaxPackage != 4<<20 || m.MaxPlugins != 20 || m.MaxPending != 5 || m.ReservedWords == nil || m.ScriptModules == nil {
		t.Fatalf("defaults %+v %v", m, err)
	}
	for _, bad := range []MarketSettings{
		{MaxPackage: 4<<20 + 1}, {MaxPackage: -1}, {MaxPlugins: 1001}, {MaxPending: -1},
		{ReservedWords: []string{"!!"}}, {ReservedWords: []string{strings.Repeat("a", 41)}}, {ScriptModules: []string{"numpy.linalg"}}, {ScriptModules: []string{"a b"}},
	} {
		if _, err := bad.Settle(); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	rules := MarketSettings{MaxPackage: 7, ScriptModules: []string{"x"}}
	if r := rules.Rules(Publisher{}); r.Scripts || r.MaxBytes != 7 || len(r.Modules) != 1 {
		t.Errorf("community %+v", r)
	}
	if !rules.Rules(Publisher{Verified: true}).Scripts || !rules.Rules(Publisher{Official: true}).Scripts {
		t.Error("verified and official publishers send scripts")
	}
}

func TestCheckName(t *testing.T) {
	if got, err := CheckName("name", "  会议纪要 ", 2, 40); err != nil || got != "会议纪要" {
		t.Errorf("%q %v", got, err)
	}
	for _, bad := range []string{"", "a", " a ", "!!", "a\nb", "a\x00b", strings.Repeat("a", 41)} {
		if _, err := CheckName("name", bad, 2, 40); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := CheckText("note", "a\nb\tc", 10, true); err != nil {
		t.Error(err)
	}
}

func TestReviewStates(t *testing.T) {
	all := []Review{Pending, Approved, Rejected, Withdrawn}
	allowed := map[Review][]Review{Pending: {Approved, Rejected, Withdrawn}, Approved: {Rejected}}
	for _, from := range all {
		for _, to := range all {
			want := false
			for _, x := range allowed[from] {
				want = want || x == to
			}
			if got := from.CanBecome(to); got != want {
				t.Errorf("%s to %s: %v", from, to, got)
			}
		}
	}
	for _, v := range []Version{{Review: Approved, Stopped: true}, {Review: Withdrawn}, {Review: Pending}} {
		if v.Installable() {
			t.Errorf("%+v can be installed", v)
		}
	}
	if p := (Plugin{Publisher: Publisher{Suspended: true}}); !p.Stopped() {
		t.Error("a suspended publisher's plugin goes on")
	}
}
