package cli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
)

// refuseUserLike refuses a new user whose name or email differs from an existing one only in
// letter case: for Xray they are one user. It looks at every enabled server, also when an
// operation adds the user to one server at a time.
func (a *App) refuseUserLike(username, email string) error {
	servers, err := a.listEnabledServers()
	if err != nil {
		return err
	}
	if email = strings.TrimSpace(email); email == "" {
		email = defaultUserEmail(username)
	}
	for _, srv := range servers {
		users, err := a.store.ListUsers(a.ctx, srv.ID)
		if err != nil {
			return err
		}
		found, ok := model.UserLike(users, username, email)
		switch {
		case !ok:
		case model.SameToXray(found.Username, username):
			return fmt.Errorf("user %q already exists on %s and differs from %q only in letter case, which Xray ignores; choose another name", found.Username, srv.Name, username)
		default:
			return fmt.Errorf("user %q on %s already has the email for %q (Xray ignores letter case); choose another one with --email", found.Username, srv.Name, username)
		}
	}
	return nil
}

// userPairs finds the pairs that a deploy of srv would bring to Xray. It reads local state only.
func (a *App) userPairs(srv model.Server) ([]model.UserPair, error) {
	wanted, err := a.canonicalUsersOnServer(srv)
	users := wanted.users
	if err != nil {
		// The deploy reports this problem itself; the saved users can still be checked.
		if users, err = a.store.ListUsers(a.ctx, srv.ID); err != nil {
			return nil, err
		}
	}
	return model.UserPairs(users, time.Now().UTC()), nil
}

func describeUserPairs(pairs []model.UserPair) (problem, fix string) {
	var names, commands []string
	for _, pair := range pairs {
		names = append(names, fmt.Sprintf("%q and %q", pair.Kept.Username, pair.Other.Username))
		commands = append(commands, "`xraykeeper user rm --username "+shellWord(pair.Other.Username)+"`")
	}
	return "Xray ignores letter case in user names and emails, so it takes these for one user and refuses the configuration or drops both: " + strings.Join(names, ", "),
		"Remove one of the two, for example " + strings.Join(commands, ", ") + ", then add this person again under another name; disabling is not enough."
}

// shellWord quotes a name only when a shell would not take it as it is.
func shellWord(name string) string {
	plain := func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-@", r) {
			return -1
		}
		return r
	}
	if strings.Map(plain, name) == "" {
		return name
	}
	return shellQuote(name)
}

// checkUserNames refuses a server whose users Xray would not accept.
func (a *App) checkUserNames(srv model.Server) error {
	pairs, err := a.userPairs(srv)
	if err != nil || len(pairs) == 0 {
		return err
	}
	problem, fix := describeUserPairs(pairs)
	return errors.New(problem + ". " + fix)
}

func (a *App) doctorUserNames(srv model.Server) doctor.Check {
	check := doctor.Check{Name: "User names", Status: doctor.StatusPass, Message: "Xray can tell all users apart"}
	pairs, err := a.userPairs(srv)
	switch {
	case err != nil:
		check.Status, check.Message = doctor.StatusFail, "users could not be read from local state"
		check.Details = []string{err.Error()}
	case len(pairs) > 0:
		check.Status = doctor.StatusFail
		check.Message, check.Hint = describeUserPairs(pairs)
	}
	return check
}

// startableUsers leaves out the later user of each pair. Changes of other users stay possible
// while a pair exists, and Xray must be able to start with the file they save.
func (a *App) startableUsers(srv model.Server, users []model.User) []model.User {
	skip := map[string]bool{}
	for _, pair := range model.UserPairs(activeUsers(users), time.Now().UTC()) {
		skip[pair.Other.Username] = true
		a.log().Warn("user left out of the saved configuration: Xray takes two users for one; see `xraykeeper doctor`", "server", srv.Name, "username", pair.Other.Username, "same_as", pair.Kept.Username)
	}
	if len(skip) == 0 {
		return users
	}
	out := make([]model.User, 0, len(users))
	for _, u := range users {
		if !skip[u.Username] {
			out = append(out, u)
		}
	}
	return out
}

func activeUsers(users []model.User) []model.User {
	out := make([]model.User, 0, len(users))
	for _, u := range users {
		if effectiveUserEnabled(u) {
			out = append(out, u)
		}
	}
	return out
}

// pairOf finds the active user that Xray removes together with user, because it removes by email
// without letter case. A user blocked by quota stays out.
func (a *App) pairOf(srv model.Server, user model.User) (*model.User, error) {
	users, err := a.store.ListUsers(a.ctx, srv.ID)
	if err != nil {
		return nil, err
	}
	for _, u := range activeUsers(users) {
		if u.UUID == user.UUID && u.Email == user.Email || !model.SameToXray(u.Email, user.Email) {
			continue
		}
		blocked, err := a.isUserBlockedByQuota(srv, u.Email)
		if err != nil {
			return nil, err
		}
		if !blocked {
			return &u, nil
		}
	}
	return nil, nil
}
