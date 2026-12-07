package corpus

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// Names looks up where paths are and how the file system spells them,
// reading each directory at most once. A directory changes, so names read
// earlier say nothing of it later: a Names serves one moment, such as one
// hook or one command. Its zero value is ready to use.
type Names struct {
	// listed holds each directory's names, by directory.
	listed map[string][]string
	// stored holds the stored name of each path asked about (storedName),
	// by path: many paths share their directories.
	stored map[string]storedName
}

type storedName struct {
	name string
	err  error
}

// Place is a corpus a file is in: the corpus's root and the file's
// spellings below it (RelPaths).
type Place struct {
	Root string
	Rels []string
}

// Places returns every corpus the file at path is in: the one above the
// path as written and the one above it with symbolic links resolved, each
// once, with the file's spellings in it. A link from one repository into
// another puts the file in both, since the scopes of each hold it. What
// was found is returned with an error for what could not be; an error
// names no path.
func (n *Names) Places(path string) ([]Place, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, bare(err)
	}
	forms, err := linked(abs)
	errs := []error{err}
	var out []Place
	for _, f := range forms {
		root, err := FindRoot(filepath.Dir(f))
		switch {
		case errors.Is(err, ErrNoCorpus):
			continue
		case err != nil:
			errs = append(errs, bare(err))
			continue
		case slices.ContainsFunc(out, func(p Place) bool { return p.Root == root }):
			continue
		}
		rels, err := n.below(root, forms)
		errs = append(errs, err)
		out = append(out, Place{root, rels})
	}
	return out, errors.Join(errs...)
}

// RelPaths returns the slash-separated paths of path relative to root, each
// spelling by which the file is reached, without duplicates: the path as
// written, the path with symbolic links resolved, and each of them with
// the names below the root as the file system stores them (which differ
// from the written ones on a file system that ignores case or Unicode
// normalization).
// A symlink in the repository that points outside it is still the
// repository path it was written as, and a path outside the repository that
// resolves into it is the repository path it resolves to. It returns nothing
// when no spelling is inside root.
//
// A spelling that cannot be found, such as a stored name in a directory
// that cannot be listed, is an error, since a scope could hold the file
// under it; the spellings that were found are returned with it, since they
// are spellings of the file all the same. An error names no path: the
// caller shows the one it was given.
func (n *Names) RelPaths(root, path string) ([]string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, bare(err)
	}
	forms, err := linked(abs)
	rels, rerr := n.below(root, forms)
	return rels, errors.Join(err, rerr)
}

// below returns the spellings below root of the file whose absolute forms,
// as written and resolved (linked), are forms.
func (n *Names) below(root string, forms []string) ([]string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, bare(err)
	}
	roots, err := linked(absRoot)
	errs := []error{err}
	var out []string
	add := func(rel string) {
		if rel = filepath.ToSlash(rel); !slices.Contains(out, rel) {
			out = append(out, rel)
		}
	}
	for _, p := range forms {
		r, below, err := meet(roots, p)
		if err != nil {
			errs = append(errs, bare(err))
			continue
		}
		if r == "" {
			continue
		}
		add(below)
		stored, err := n.storedBelow(r, below)
		if err != nil {
			errs = append(errs, bare(err))
			continue
		}
		add(stored)
	}
	return out, errors.Join(errs...)
}

// Stored returns rel, a slash-separated path below the directory dir, with
// each name as its directory stores it, following no link: it is how a
// name in a working tree, such as one Git reports, is spelled, since Git
// follows no link inside the tree. An error names no path.
func (n *Names) Stored(dir, rel string) (string, error) {
	stored, err := n.storedBelow(dir, filepath.FromSlash(rel))
	return filepath.ToSlash(stored), bare(err)
}

// meet returns the spelling of the root p is under and the part of p below
// it: the root p is spelled under, or else the one that an ancestor of p
// is, however that ancestor is spelled. Only the names below the root are
// then looked up: the directories above it can hold many entries, as a
// temporary directory does, and listing them costs tens of milliseconds.
// It returns no root when p is not below one.
func meet(roots []string, p string) (string, string, error) {
	for _, r := range roots {
		if below, ok := under(r, p); ok && below != "" {
			return r, below, nil
		}
	}
	var infos []fs.FileInfo
	for _, r := range roots {
		fi, err := os.Stat(r)
		if err != nil {
			return "", "", err
		}
		infos = append(infos, fi)
	}
	for a := filepath.Dir(p); ; a = filepath.Dir(a) {
		fi, err := os.Stat(a)
		switch {
		case err == nil:
			for i, info := range infos {
				if os.SameFile(fi, info) {
					below, _ := under(a, p)
					return roots[i], below, nil
				}
			}
		case !absent(err):
			return "", "", err
		}
		if filepath.Dir(a) == a {
			return "", "", nil
		}
	}
}

// Canonical returns one spelling for an existing directory, whichever path
// reached it: symbolic links resolved, and names as the file system stores
// them. State kept per repository is keyed by it, so that two paths to the
// same repository are one repository. An error names no path.
func (n *Names) Canonical(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", bare(err)
	}
	r, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", bare(err)
	}
	if s, ok := storedResolved(r); ok {
		return s, nil
	}
	vol := filepath.VolumeName(r)
	top := vol + string(filepath.Separator)
	below, err := n.storedBelow(top, strings.TrimPrefix(r[len(vol):], string(filepath.Separator)))
	if err != nil {
		return "", bare(err)
	}
	return filepath.Join(top, below), nil
}

// linked returns the absolute path abs as written and with symbolic links
// resolved, without duplicates; when the links cannot be resolved, abs
// alone and why.
func linked(abs string) ([]string, error) {
	resolved, err := evalExisting(abs)
	if err != nil {
		return []string{abs}, bare(err)
	}
	if resolved == abs {
		return []string{abs}, nil
	}
	return []string{abs, resolved}, nil
}

// under returns the part of p below dir, when p is spelled under dir.
func under(dir, p string) (string, bool) {
	sep := string(filepath.Separator)
	if !strings.HasSuffix(dir, sep) {
		dir += sep
	}
	return strings.CutPrefix(p, dir)
}

// bare returns err without the path an operation on a file wraps it with.
func bare(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return pe.Err
	}
	return err
}

// maxLinks is how many symbolic links one path may go through, as Linux
// allows (filepath.EvalSymlinks allows 255).
const maxLinks = 40

// evalExisting resolves the symbolic links of p, so a file that is about to
// be created still maps where it will be: the longest existing prefix is
// resolved and the rest kept as written, and a link whose target is not
// there yet, such as alias.java -> src/New.java, is followed to its target,
// where writing through it creates the file. Only a path that is not there
// is taken as one to be created: any other failure, such as a loop of links
// or a directory that cannot be searched, is returned.
func evalExisting(p string) (string, error) {
	return evalLinks(p, 0)
}

func evalLinks(p string, links int) (string, error) {
	r, err := filepath.EvalSymlinks(p)
	if err == nil {
		return r, nil
	}
	if !absent(err) {
		return "", err
	}
	// EvalSymlinks says that something on the way is not there: p itself,
	// a directory above it, or the target of a link among them.
	parent := filepath.Dir(p)
	if parent == p {
		return "", err
	}
	dir, err := evalLinks(parent, links)
	if err != nil {
		return "", err
	}
	at := filepath.Join(dir, filepath.Base(p))
	fi, err := os.Lstat(at)
	switch {
	case absent(err):
		return at, nil
	case err != nil:
		return "", err
	case fi.Mode()&fs.ModeSymlink == 0:
		// It is there now, though EvalSymlinks did not find it: it came
		// while p was being resolved.
		return at, nil
	}
	if links++; links > maxLinks {
		return "", errTooManyLinks
	}
	target, err := os.Readlink(at)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	return evalLinks(target, links)
}

var errTooManyLinks = errors.New("too many levels of symbolic links")

func (n *Names) names(dir string) ([]string, error) {
	if names, ok := n.listed[dir]; ok {
		return names, nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return nil, err
	}
	if n.listed == nil {
		n.listed = map[string][]string{}
	}
	n.listed[dir] = names
	return names, nil
}

// storedBelow returns rel, a relative path below the directory dir, with
// the name of each existing component replaced by the name its directory
// holds it under; from the first component that is not there, the rest is
// kept as written, so a file about to be created is placed where it will
// be. Symbolic links are not resolved: a link is named as its directory
// stores it.
//
// The names come from the directories themselves, not from what the
// platform or Go takes for equal names, so it holds on any file system,
// whichever case and normalization it ignores.
func (n *Names) storedBelow(dir, rel string) (string, error) {
	if rel == "" {
		return "", nil
	}
	names := strings.Split(rel, string(filepath.Separator))
	at := dir
	for i, name := range names {
		got, err := n.storedName(at, name)
		if absent(err) {
			break
		}
		if err != nil {
			return "", err
		}
		names[i] = got
		at = filepath.Join(at, got)
	}
	return filepath.Join(names...), nil
}

var (
	errNoStoredName = errors.New("no entry of its directory is the file the name opens")
	errManyNames    = errors.New("the file the name opens is held under several names, hard links, and which of them it reaches is not known")
)

// storedName returns the name under which the directory dir holds the
// entry that name reaches. It is name when dir holds an entry spelled so;
// otherwise the one entry that is the same file. An error that absent
// accepts says nothing is there.
//
// Two entries can be the same file, hard links, so sameness alone names an
// entry only when one entry has it; when more do, which of them name
// reached is not known, and that is an error.
func (n *Names) storedName(dir, name string) (string, error) {
	p := filepath.Join(dir, name)
	s, ok := n.stored[p]
	if !ok {
		s.name, s.err = n.findStored(dir, name)
		if n.stored == nil {
			n.stored = map[string]storedName{}
		}
		n.stored[p] = s
	}
	return s.name, s.err
}

func (n *Names) findStored(dir, name string) (string, error) {
	target, err := os.Lstat(filepath.Join(dir, name))
	if err != nil {
		return "", err
	}
	entries, err := n.names(dir)
	if err != nil {
		return "", err
	}
	if slices.Contains(entries, name) {
		return name, nil
	}
	found := ""
	for _, e := range entries {
		fi, err := os.Lstat(filepath.Join(dir, e))
		if absent(err) {
			continue // gone since the directory was read
		}
		if err != nil {
			return "", err
		}
		if os.SameFile(target, fi) {
			if found != "" {
				return "", errManyNames
			}
			found = e
		}
	}
	if found == "" {
		return "", errNoStoredName
	}
	return found, nil
}

// absent reports whether err says that nothing is at a path: the path, or
// a directory on the way to it, is not there or is not a directory. Any
// other error leaves what is there unknown.
func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}
