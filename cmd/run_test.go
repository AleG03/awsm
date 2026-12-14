package cmd

import (
	"os/exec"
	"reflect"
	"sort"
	"testing"

	"awsm/internal/aws"
)

func TestSelectAndExpandRunTargets(t *testing.T) {
	all := []aws.ProfileInfo{
		{Name: "a-admin", Type: aws.ProfileTypeSSO, SSOSession: "acme", SSORoleName: "Admin", Region: "eu-west-1"},
		{Name: "a-ro", Type: aws.ProfileTypeSSO, SSOSession: "acme", SSORoleName: "ReadOnly", Region: "eu-west-1"},
		{Name: "b-admin", Type: aws.ProfileTypeSSO, SSOSession: "acme", SSORoleName: "admin", Region: "us-east-1"},
		{Name: "other", Type: aws.ProfileTypeSSO, SSOSession: "zeta", SSORoleName: "Admin"},
		{Name: "keys", Type: aws.ProfileTypeKey},
	}
	names := func(ps []aws.ProfileInfo) (out []string) {
		for _, p := range ps {
			out = append(out, p.Name)
		}
		return
	}

	cases := []struct {
		name              string
		single, sso, role string
		list              []string
		want              []string
		wantErr           bool
	}{
		{name: "single", single: "keys", want: []string{"keys"}},
		{name: "single missing", single: "nope", wantErr: true},
		{name: "list", list: []string{"other", "keys"}, want: []string{"other", "keys"}},
		{name: "list missing", list: []string{"keys", "nope"}, wantErr: true},
		{name: "sso", sso: "acme", want: []string{"a-admin", "a-ro", "b-admin"}},
		{name: "sso unknown", sso: "nope", wantErr: true},
		{name: "sso+role case-insensitive", sso: "acme", role: "ADMIN", want: []string{"a-admin", "b-admin"}},
		{name: "list+role", list: []string{"a-ro", "other"}, role: "admin", want: []string{"other"}},
		{name: "role matches nothing", sso: "acme", role: "Billing", wantErr: true},
	}
	for _, c := range cases {
		got, err := selectRunProfiles(all, c.single, c.list, c.sso, c.role)
		if (err != nil) != c.wantErr {
			t.Fatalf("%s: err = %v, wantErr %v", c.name, err, c.wantErr)
		}
		if !c.wantErr && !reflect.DeepEqual(names(got), c.want) {
			t.Fatalf("%s: got %v, want %v", c.name, names(got), c.want)
		}
	}

	two := all[:2]
	if got, want := expandRunTargets(two, nil), []runTarget{{"a-admin", "eu-west-1"}, {"a-ro", "eu-west-1"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("default regions: got %v", got)
	}
	got := expandRunTargets(two, []string{"us-east-1", "eu-central-1"})
	want := []runTarget{{"a-admin", "us-east-1"}, {"a-admin", "eu-central-1"}, {"a-ro", "us-east-1"}, {"a-ro", "eu-central-1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("explicit regions: got %v", got)
	}
}

func TestRunParallelTargetsCollectsFailures(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	targets := []runTarget{{"a", "eu-west-1"}, {"b", "eu-west-1"}, {"c", ""}, {"b", "us-east-1"}}
	args := []string{"sh", "-c", `[ "$AWS_PROFILE" = b ] && exit 3; exit 0`}
	got := runParallelTargets(sh, args, targets, map[string]*aws.TempCredentials{}, 2)
	sort.Strings(got)
	want := []string{"b · eu-west-1 (exit 3)", "b · us-east-1 (exit 3)"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
