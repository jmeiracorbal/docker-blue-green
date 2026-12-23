package doctor

import (
	"os/exec"
	"strings"
)

// gitFiles lists tracked files. It reports false when the directory is not a
// Git work tree or Git is unavailable, in which case the check is skipped.
func gitFiles(root string) ([]string, bool) {
	out, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		return nil, false
	}
	if len(out) == 0 {
		return nil, true
	}
	return strings.Split(strings.TrimRight(string(out), "\x00"), "\x00"), true
}
