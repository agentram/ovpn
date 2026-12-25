package model

import (
	"sort"
	"strings"
	"time"
)

// xrayKey is what Xray finds a user by: the email in lower case.
func xrayKey(email string) string { return strings.ToLower(email) }

// SameToXray reports whether Xray takes two emails for one user.
func SameToXray(a, b string) bool { return xrayKey(a) == xrayKey(b) }

// UserLike finds the user that a new one would meet: another name or email that differs only in
// letter case, or an email that is already taken. A user with exactly this name is not reported.
func UserLike(users []User, username, email string) (User, bool) {
	for _, u := range users {
		if u.Username != username && (SameToXray(u.Username, username) || SameToXray(u.Email, email)) {
			return u, true
		}
	}
	return User{}, false
}

// UserPair is two users of one server that Xray takes for one. Kept was added first.
type UserPair struct{ Kept, Other User }

// UserPairs finds the pairs that break a server. Xray refuses a configuration with two active
// ones. A disabled or expired one is removed from the runtime by email, and the active one with it.
func UserPairs(users []User, now time.Time) []UserPair {
	sorted := append([]User(nil), users...)
	// A user that is not saved yet has no ID and comes last.
	sort.SliceStable(sorted, func(i, j int) bool {
		x, y := sorted[i].ID, sorted[j].ID
		return x != 0 && (y == 0 || x < y)
	})
	groups := map[string][]User{}
	var order []string
	for _, u := range sorted {
		key := xrayKey(u.Email)
		if groups[key] == nil {
			order = append(order, key)
		}
		groups[key] = append(groups[key], u)
	}
	var pairs []UserPair
	for _, key := range order {
		group, active := groups[key], false
		for _, u := range group {
			active = active || IsEffectivelyEnabled(u.Enabled, u.ExpiryDate, now)
		}
		for _, other := range group[1:] {
			if active {
				pairs = append(pairs, UserPair{Kept: group[0], Other: other})
			}
		}
	}
	return pairs
}
