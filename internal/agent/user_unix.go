//go:build !windows

package agent

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"syscall"
)

// setUser makes cmd run as the named user or numeric uid, with that user's
// primary group and supplementary groups. It returns the HOME, USER and
// LOGNAME entries for that user, to be applied before the request's own env.
func setUser(cmd *exec.Cmd, name string) ([]string, error) {
	if name == "" {
		return nil, nil
	}
	u, err := user.Lookup(name)
	if err != nil {
		if _, perr := strconv.ParseUint(name, 10, 32); perr != nil {
			return nil, fmt.Errorf("exec: unknown user %q", name)
		}
		u, err = user.LookupId(name)
		if err != nil {
			// A bare uid with no passwd entry still works; it has no home.
			u = &user.User{Uid: name, Gid: name}
		}
	}
	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("exec: user %q has a non-numeric uid", name)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("exec: user %q has a non-numeric gid", name)
	}
	var groups []uint32
	if ids, gerr := u.GroupIds(); gerr == nil {
		for _, g := range ids {
			if n, perr := strconv.ParseUint(g, 10, 32); perr == nil {
				groups = append(groups, uint32(n))
			}
		}
	}
	// An unprivileged agent cannot switch accounts, and asking to stay put
	// would still fail in setgroups, so only switch when the account differs.
	if u.Uid != strconv.Itoa(os.Geteuid()) || u.Gid != strconv.Itoa(os.Getegid()) {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{
			Uid: uint32(uid), Gid: uint32(gid), Groups: groups,
		}}
	}
	env := []string{"USER=" + u.Username, "LOGNAME=" + u.Username}
	if u.HomeDir != "" {
		env = append(env, "HOME="+u.HomeDir)
	}
	return env, nil
}
