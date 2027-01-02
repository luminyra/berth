package berth

import (
	"strings"
	"testing"
)

func TestEnrollmentConfig(t *testing.T) {
	const target = "\n[[apps]]\nid=\"workload\"\nrequires_enrollment=true\n"
	const grant = "\nenrollment_role=\"berth_enroll\"\nenrollment_targets=[\"workload\"]\n"
	for _, tc := range []struct {
		name, extra string
		valid       bool
	}{
		{"explicit grant", grant + target, true}, {"undelegated dormant tenant", target, true}, {"role without delegation", "\nenrollment_role=\"r\"\n", false},
		{"unconfigured target", grant, false}, {"self", strings.ReplaceAll(grant, "workload", "app-1") + target, false},
		{"wildcard", strings.ReplaceAll(grant, "workload", "*") + target, false}, {"duplicate", strings.ReplaceAll(grant, "[\"workload\"]", "[\"workload\",\"workload\"]") + target, false},
		{"reused role", "\nconsole_admin_role=\"berth_enroll\"" + grant + target, false}, {"pending controller", "\nrequires_enrollment=true" + grant + target, false},
		{"platform role on workload", grant + target + "console_operator_role=\"ops\"\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := load(t, strings.Replace(valid(t), "\n[auth]", tc.extra+"\n[auth]", 1))
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, err=%v", tc.valid, err)
			}
		})
	}
}

func TestConsoleAppConfig(t *testing.T) {
	const role = "\nconsole_admin_role=\"berth_admin\"\n"
	for _, tc := range []struct {
		name, extra string
		valid       bool
	}{
		{"operators", role + "console_app=\"deck\"\n", true},
		{"without a role", "\nconsole_app=\"deck\"\n", false},
		{"a served app", role + "console_app=\"app-1\"\n", false},
		{"two apps", role + "console_app=\"deck\"\n[[apps]]\nid=\"app-2\"" + role + "console_app=\"deck\"\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := load(t, strings.Replace(valid(t), "\n[auth]", tc.extra+"\n[auth]", 1))
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, err=%v", tc.valid, err)
			}
		})
	}
}
