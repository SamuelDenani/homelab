package manifest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"homelab/internal/paths"
)

// protected gives control of the machine, or of every other app, to whoever can
// read it. No app list grants these, what is inside them, or a folder that has
// one of them inside.
var protected = []string{
	"/run/docker.sock", "/var/run/docker.sock",
	"/var/lib/docker",
	"/var/lib/homelab",
	"/run/credentials", "/var/run/credentials",
}

// Protected reports whether the host path is one no app may ever mount.
func Protected(path string) bool { return holdsProtected(path) || insideProtected(path) }

// isCatalog reports whether the path is the folder of the catalog, and not
// something that only leads to it.
func isCatalog(path string) bool {
	catalog := paths.CatalogDir()
	if filepath.Clean(path) != catalog {
		return false
	}
	real, err := resolve(path)
	want, wantErr := resolve(catalog)
	return err == nil && wantErr == nil && real == want
}

func holdsProtected(path string) bool {
	return anyProtected(path, func(p, secret string) bool { return under(p, secret) })
}

func insideProtected(path string) bool {
	return anyProtected(path, func(p, secret string) bool { return under(secret, p) })
}

func anyProtected(path string, match func(path, secret string) bool) bool {
	for _, p := range spellings(path) {
		// The folder of the homelab may be somewhere else (HOMELAB_ROOT).
		for _, secret := range append(slices.Clone(protected), paths.VarDir()) {
			for _, s := range spellings(secret) {
				if match(p, s) {
					return true
				}
			}
		}
	}
	return false
}

// spellings is the path as written and, when it can be resolved, the place it
// really leads to.
func spellings(path string) []string {
	out := []string{filepath.Clean(path)}
	if real, err := resolve(path); err == nil && real != out[0] {
		out = append(out, real)
	}
	return out
}

// under reports whether path is dir or something inside it.
func under(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// repoRoot is the nearest folder, going up from dir, that has a `.git`, which
// is a file in a worktree or submodule. Without one it is dir itself.
func repoRoot(dir string) (string, error) {
	for at := dir; ; at = filepath.Dir(at) {
		if _, err := os.Lstat(filepath.Join(at, ".git")); err == nil {
			return resolve(at)
		}
		if at == filepath.Dir(at) {
			return resolve(dir)
		}
	}
}

// inRepo reports whether path stays inside root (already resolved) after every
// symlink is followed. A `..` after a symlink means one thing to Docker, which
// cleans the text first, and another to the system, so both must stay inside.
func inRepo(root, path string) bool {
	for _, p := range []string{path, filepath.Clean(path)} {
		if real, err := resolve(p); err != nil || !under(root, real) {
			return false
		}
	}
	return true
}

const maxLinks = 255

// resolve follows every symlink of an absolute path, one component at a time.
// Unlike filepath.EvalSymlinks it accepts a path that does not exist yet: it
// resolves as far as there is something to resolve, dangling links included.
func resolve(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("caminho relativo")
	}
	const slash = string(filepath.Separator)
	done, rest, links := slash, strings.Split(path, slash), 0
	for len(rest) > 0 {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			done = filepath.Dir(done)
			continue
		}
		next := filepath.Join(done, part)
		info, err := os.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			done = next
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			done = next
			continue
		}
		if links++; links > maxLinks {
			return "", errors.New("links simbolicos em circulo")
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(target) {
			done = slash
		}
		rest = append(strings.Split(target, slash), rest...)
	}
	return done, nil
}
