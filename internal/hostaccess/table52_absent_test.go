package hostaccess

import (
	"errors"
	"strings"
	"testing"

	"hydrascale/internal/execx"
)

var errExitStatus2 = errors.New("exit status 2")

func TestAbsentTable52GivesAnEmptyIPv4RouteList(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{
		Output: []byte("Error: ipv4: FIB table does not exist.\nDump terminated\n"),
		Err:    errExitStatus2,
	}, "ip", "netns", "exec", "ns-corp", "ip", "route", "show", "table", "52")
	m := &Manager{Runner: rec}

	routes, err := m.listNsTableRoutes("ns-corp", "10.200.0.0/30")
	if err != nil {
		t.Fatalf("an absent table 52 returned the error %v", err)
	}
	if len(routes) != 0 {
		t.Fatalf("routes = %v, want an empty list", routes)
	}
}

func TestAbsentTable52GivesAnEmptyIPv6RouteList(t *testing.T) {
	rec := execx.NewRecorder(t)
	rec.Script(execx.Result{
		Output: []byte("Error: ipv6: FIB table does not exist.\nDump terminated\n"),
		Err:    errExitStatus2,
	}, "ip", "netns", "exec", "ns-corp", "ip", "-6", "route", "show", "table", "52")
	m := &Manager{Runner: rec}

	routes, err := m.listNsTableRoutesV6("ns-corp")
	if err != nil {
		t.Fatalf("an absent table 52 returned the error %v", err)
	}
	if len(routes) != 0 {
		t.Fatalf("routes = %v, want an empty list", routes)
	}
}

func TestOtherTable52ErrorsStillReturnAnError(t *testing.T) {
	rec := execx.NewRecorder(t)
	res := execx.Result{Output: []byte("Cannot open network namespace \"ns-corp\"\n"), Err: errExitStatus2}
	rec.Script(res, "ip", "netns", "exec", "ns-corp", "ip", "route", "show", "table", "52")
	rec.Script(res, "ip", "netns", "exec", "ns-corp", "ip", "-6", "route", "show", "table", "52")
	m := &Manager{Runner: rec}

	if _, err := m.listNsTableRoutes("ns-corp", "10.200.0.0/30"); err == nil ||
		!strings.Contains(err.Error(), "Cannot open network namespace") {
		t.Errorf("IPv4 error = %v, want one that carries the command output", err)
	}
	if _, err := m.listNsTableRoutesV6("ns-corp"); err == nil ||
		!strings.Contains(err.Error(), "Cannot open network namespace") {
		t.Errorf("IPv6 error = %v, want one that carries the command output", err)
	}
}
