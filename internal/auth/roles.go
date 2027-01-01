// Package auth knows the API keys, their roles, and what each role may do.
package auth

import "slices"

// Role is what a key is for.
type Role string

// Roles. Only a platform key acts for more than one tenant.
const (
	Platform  Role = "platform"
	Owner     Role = "owner"
	Developer Role = "developer"
	Viewer    Role = "viewer"
)

// TenantRole reports whether a key of a tenant can have the role.
func (r Role) TenantRole() bool { return r == Owner || r == Developer || r == Viewer }

// Action is something that a request does.
type Action string

// Actions.
const (
	ManageTenants  Action = "manage-tenants"  // create and delete tenants, set quotas
	ManageKeys     Action = "manage-keys"     // list, make, and revoke keys of a tenant
	ManageProjects Action = "manage-projects" // create, change, and delete projects and what is in them
	ReadActivity   Action = "read-activity"   // who changed what in a tenant
	SetLimits      Action = "set-limits"      // limits of a Box, within the quota
	Deploy         Action = "deploy"          // deploy and roll back
	EditVariables  Action = "edit-variables"  // read and change variables; secret values are never read
	ReadLogs       Action = "read-logs"
	ReadStatus     Action = "read-status"
)

// allowed is the only place that says who may do what.
var allowed = map[Action][]Role{
	ManageTenants:  {Platform},
	ManageKeys:     {Platform, Owner},
	ManageProjects: {Platform, Owner},
	ReadActivity:   {Platform, Owner},
	SetLimits:      {Platform, Owner},
	Deploy:         {Platform, Owner, Developer},
	EditVariables:  {Platform, Owner, Developer},
	ReadLogs:       {Platform, Owner, Developer, Viewer},
	ReadStatus:     {Platform, Owner, Developer, Viewer},
}

// May reports whether the role allows the action. Nobody may do an unknown
// action.
func (r Role) May(a Action) bool { return slices.Contains(allowed[a], r) }
