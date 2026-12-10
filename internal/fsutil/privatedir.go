// Package fsutil holds small filesystem helpers shared by the server and the tmux runner.
package fsutil

import (
	"fmt"
	"os"
	"syscall"
)

// PrivateDir makes sure path is a directory that only the current user can enter, creating it
// with mode 0700 if needed.
//
// ntmux keeps short-lived files in predictable places under the shared temp directory
// (/tmp/ntmux-uploads-<uid>, /tmp/ntmux-ssh-<uid>). On a machine with other accounts, anyone can
// create those names first, as a directory they own or as a symlink to somewhere else, so an
// existing path is only accepted when it is a real directory, owned by this user, with no group
// or world access.
func PrivateDir(path string) error {
	err := os.Mkdir(path, 0o700)
	if err == nil {
		return nil
	}
	if !os.IsExist(err) {
		return err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("%s exists and is not a plain directory", path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is owned by uid %d, not by this user", path, st.Uid)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is accessible to other users (mode %04o); remove it or chmod 700", path, fi.Mode().Perm())
	}
	return nil
}
