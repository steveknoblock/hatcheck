package main

import "strings"

// Who may change a name.
//
// A name is a label such as "<user ID>/deep/notebook/ideas". Reading names is
// open to everyone, but creating or repointing one is not: a signed-in user
// may change only names under their own user ID, and an admin (someone
// presenting an admin capability) may change any. Without this rule anyone
// could repoint another user's notebook at text of their own.
//
// The rule is about the label, not about who first created it, so it needs no
// extra record: the user ID in front is the owner. Names that were made
// before this rule, such as "deep/notebook/ideas", belong to no user and
// can be changed only by an admin.

// ownsName reports whether principal is the owner of the full name label.
// The label must start with the user ID followed by a slash. IDs are matched
// exactly, so "u1" owns "u1/notes" but not "u10/notes", and a user ID that
// itself contains a slash, or is empty, owns nothing.
func ownsName(principal, fullLabel string) bool {
	if principal == "" || strings.Contains(principal, "/") {
		return false
	}
	return strings.HasPrefix(fullLabel, principal+"/")
}

// mayChangeName reports whether a request may create or repoint the name.
func mayChangeName(vr VerifiedRequest, fullLabel string) bool {
	return vr.Capability.Perm == PermAdmin || ownsName(vr.Principal, fullLabel)
}

// isAdmin reports whether the request presented an admin capability.
func isAdmin(vr VerifiedRequest) bool {
	return vr.Capability.Perm == PermAdmin
}
