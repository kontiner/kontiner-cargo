package auth

import "testing"

// Written out on purpose, and not made from the table in roles.go: a change
// of who may do what must be made twice.
func TestWhoMayDoWhat(t *testing.T) {
	roles := []Role{Platform, Owner, Developer, Viewer}
	want := map[Action][4]bool{
		//               platform owner developer viewer
		ManageTenants:  {true, false, false, false},
		ManageKeys:     {true, true, false, false},
		ManageProjects: {true, true, false, false},
		ReadActivity:   {true, true, false, false},
		SetLimits:      {true, true, false, false},
		Deploy:         {true, true, true, false},
		EditVariables:  {true, true, true, false},
		ReadLogs:       {true, true, true, true},
		ReadStatus:     {true, true, true, true},
	}
	for action, row := range want {
		for i, role := range roles {
			if got := role.May(action); got != row[i] {
				t.Errorf("%s may %s: %v, want %v", role, action, got, row[i])
			}
		}
	}
	for action := range allowed {
		if _, ok := want[action]; !ok {
			t.Errorf("%s is not in this test", action)
		}
	}
	if Platform.May("unknown") || Role("").May(ReadStatus) {
		t.Error("an unknown action or role is allowed")
	}
}
