package corpus

import (
	"errors"
	"github.com/kawasima/chroniclr/internal/fsread"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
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
	mode fs.FileMode // of the entry, its link not followed
	err  error
}

// Place is a corpus one file is in: the corpus's root and the file's
// spellings below it (RelPaths). The spellings are of one file, since a
// scope matches a file when it holds any of them and excludes it when it
// excludes any: places of several files are kept apart, never merged.
type Place struct {
	Root string
	Rels []string
}

// Places returns every corpus the file at path is in: the one holding
// each symbolic link the path goes through, and the one holding the file,
// each once, however its root is spelled (SameDir), with all the file's
// spellings in it (linked). A link from one repository into another, to
// any directory of it or to its root, puts the file in both, since the
// scopes of each hold it. What
// was found is returned with an error for what could not be; an error
// names no path.
func (n *Names) Places(path string) ([]Place, error) {
	abs, err := absolute(path)
	if err != nil {
		return nil, bare(err)
	}
	forms, homes, err := linked(abs)
	errs := []error{err}
	var out []Place
	for _, h := range homes {
		root, err := FindRoot(h)
		switch {
		case errors.Is(err, ErrNoCorpus):
			continue
		case err != nil:
			errs = append(errs, bare(err))
			continue
		}
		rels, err := n.below(root, forms)
		errs = append(errs, err)
		i := slices.IndexFunc(out, func(p Place) bool { return SameDir(p.Root, root) })
		if i < 0 {
			out = append(out, Place{Root: root})
			i = len(out) - 1
		}
		for _, r := range rels {
			if !slices.Contains(out[i].Rels, r) {
				out[i].Rels = append(out[i].Rels, r)
			}
		}
	}
	return out, errors.Join(errs...)
}

// SameDir reports whether a and b are the same directory, by the file
// system, whatever spells them.
func SameDir(a, b string) bool {
	if a == b {
		return true
	}
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	return err == nil && os.SameFile(fa, fb)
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
	abs, err := absolute(path)
	if err != nil {
		return nil, bare(err)
	}
	forms, _, err := linked(abs)
	rels, rerr := n.below(root, forms)
	return rels, errors.Join(err, rerr)
}

// below returns the spellings below root of the file whose absolute forms,
// as written and resolved (linked), are forms.
func (n *Names) below(root string, forms []string) ([]string, error) {
	absRoot, err := absolute(root)
	if err != nil {
		return nil, bare(err)
	}
	roots, _, err := linked(absRoot)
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
		stored, err := n.storedBelow(r, below, true)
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
// follows no link inside the tree. From a name that is not a directory of
// the tree, such as a link that replaced a directory Git still names, the
// rest is kept as given, since what is behind it is not the file Git
// names. An error names no path.
func (n *Names) Stored(dir, rel string) (string, error) {
	stored, err := n.storedBelow(dir, filepath.FromSlash(rel), false)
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

// linked returns the forms of the absolute path abs, without duplicates,
// and the directories its corpora are found from (FindRoot). The forms are
// as written, with symbolic links resolved (resolve), and, for each link
// the path goes through, as it stands at that link: from the directory
// holding the link, through the link's name and on as written. The
// directories are, for each link, the one holding it, which a corpus there
// names it by, and the one holding the file, or when the path cannot be
// resolved, the one it reached: a corpus is found from a
// directory reached, never by going up a path through a link, which
// leads into the link's directory instead.
//
// Cleaning takes .. by the name before it, which after a symbolic link
// names another directory than the system reaches, so a form other than
// the resolved one is one only when it reaches the file: when it has no
// .., or once cleaned resolves where abs does. When abs cannot be
// resolved, the forms that have no .., and why.
func linked(abs string) (forms, homes []string, err error) {
	resolved, crossed, reached, err := walk(abs)
	add := func(form string) {
		plain := !slices.Contains(strings.Split(form, string(filepath.Separator)), "..")
		form = filepath.Clean(form)
		if !plain && err == nil {
			if r, rerr := resolve(form); rerr != nil || r != resolved {
				return
			}
		}
		if (plain || err == nil) && !slices.Contains(forms, form) {
			forms = append(forms, form)
		}
	}
	add(abs)
	if err == nil {
		add(resolved)
	}
	for _, c := range crossed {
		add(c.form)
		homes = append(homes, c.dir)
	}
	if err == nil {
		homes = append(homes, filepath.Dir(resolved))
	} else {
		homes = append(homes, reached)
	}
	return forms, homes, bare(err)
}

// Abs returns the path p names from the directory dir as the system
// resolves it. On Windows, which takes .. by the name before it, that is
// the joined path cleaned; elsewhere .. leaves whatever directory a
// symbolic link before it led to, so p is joined as written, since
// cleaning first could name another file (resolve).
func Abs(dir, p string) string {
	switch {
	case dotDotByName && filepath.IsAbs(p):
		return filepath.Clean(p)
	case dotDotByName:
		return filepath.Join(dir, p)
	case filepath.IsAbs(p) || dir == "":
		return p
	}
	return dir + string(filepath.Separator) + p
}

// Path returns the absolute path p names from the directory dir (Abs),
// spelled so that cleaning it or joining names to it keeps it where it
// leads: as written and cleaned when that reaches where p does, else with
// its symbolic links resolved (linked). A path taken in from outside goes
// through it once, and is then joined and cleaned freely.
func Path(dir, p string) (string, error) {
	forms, _, err := linked(Abs(dir, p))
	if len(forms) == 0 {
		return "", err
	}
	return forms[0], nil
}

// Workdir returns the absolute path dir as the system goes on from it, to
// a relative path or up by ..: on Linux and macOS, which take .. after
// the directory reached, where it leads, with its symbolic links
// resolved; on Windows, which takes .. by the name before it, its names,
// cleaned. A working directory is taken in this way, so that every path
// worked out from it, joined, made relative or walked up, is worked out
// as the system would. Where dir cannot be resolved, where it is is not
// known, which is an error, naming no path, and dir is returned as given.
// The directory itself, as a repository is kept by, is Resolve's.
func Workdir(dir string) (string, error) {
	resolved, _, _, err := walk(dir)
	switch {
	case err != nil:
		return dir, bare(err)
	case dotDotByName:
		return filepath.Clean(dir), nil
	}
	return resolved, nil
}

// Resolve returns the absolute path p with its symbolic links resolved,
// as the system resolves it when p is opened (resolve).
func Resolve(p string) (string, error) { return resolve(p) }

// dotDotByName is whether the system takes .. by the name before it, as
// Windows does, rather than by the directory reached.
const dotDotByName = runtime.GOOS == "windows"

// absolute returns p from the working directory (Abs).
func absolute(p string) (string, error) {
	if filepath.IsAbs(p) {
		return Abs("", p), nil
	}
	wd, err := os.Getwd()
	return Abs(wd, p), err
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
// allows.
const maxLinks = 40

// resolve returns the absolute path p with its symbolic links resolved, as
// the system resolves it when p is opened or created: each name in turn,
// a .. leaving the directory reached so far, whatever names led there. A
// file about to be created maps where it will be: from the first name
// that is not there the rest is kept as written, and a link whose target
// is not there yet, such as alias.java -> src/New.java, is followed to
// its target, where writing through it creates the file. A .. after a name
// that is not there names nothing the system could create, and is an
// error, as is a name before others that is not a directory, and any
// failure other than a name not being there, such as a loop of links or a
// directory that cannot be searched. It is not
// filepath.EvalSymlinks, which takes .. by the directory reached on
// Windows too, where the system takes it by name, and fails on a path
// not there yet.
func resolve(p string) (string, error) {
	r, _, _, err := walk(p)
	return r, err
}

// A crossing is where a path went through a symbolic link: dir, the
// directory holding the link, and form, the path from there through the
// link's name and on as it then stood, unresolved.
type crossing struct{ dir, form string }

// walk is resolve, which also returns where the path went through links
// and, when it fails, the directory it had reached: what was found before
// a failure holds all the same.
func walk(p string) (resolved string, crossed []crossing, reached string, err error) {
	if dotDotByName {
		p = filepath.Clean(p)
	}
	sep := string(filepath.Separator)
	vol := filepath.VolumeName(p)
	done, rest := vol+sep, strings.Split(p[len(vol):], sep)
	fail := func(err error) (string, []crossing, string, error) { return "", crossed, done, err }
	for links := 0; len(rest) > 0; {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			// .. is looked up in the directory reached, which takes leave
			// to search it, as any other name does.
			if _, err := os.Stat(done + sep + ".."); err != nil {
				return fail(err)
			}
			done = filepath.Dir(done)
			continue
		}
		at := filepath.Join(done, name)
		fi, err := os.Lstat(at)
		switch {
		case absent(err) && slices.Contains(rest, ".."):
			return fail(errPastMissing)
		case absent(err):
			return filepath.Join(append([]string{at}, rest...)...), crossed, "", nil
		case err != nil:
			return fail(err)
		case fi.Mode()&fs.ModeSymlink != 0:
		case len(rest) > 0 && !fi.IsDir():
			// Only a directory is gone through: the system refuses the
			// path, whatever follows, .. included.
			return fail(&fs.PathError{Op: "resolve", Path: at, Err: syscall.ENOTDIR})
		default:
			done = at
			continue
		}
		if links++; links > maxLinks {
			return fail(errTooManyLinks)
		}
		crossed = append(crossed, crossing{done, strings.Join(append([]string{at}, rest...), sep)})
		target, err := os.Readlink(at)
		if err != nil {
			return fail(err)
		}
		if filepath.IsAbs(target) {
			v := filepath.VolumeName(target)
			done, target = v+sep, target[len(v):]
		}
		rest = append(strings.Split(target, sep), rest...)
		if dotDotByName {
			// The target is taken from the link's directory by name too.
			q := filepath.Clean(done + sep + strings.Join(rest, sep))
			v := filepath.VolumeName(q)
			done, rest = v+sep, strings.Split(q[len(v):], sep)
		}
	}
	return done, crossed, "", nil
}

var errPastMissing = errors.New("a .. follows a directory that is not there, so the path names nothing that could be created")

var errTooManyLinks = errors.New("too many levels of symbolic links")

func (n *Names) names(dir string) ([]string, error) {
	if names, ok := n.listed[dir]; ok {
		return names, nil
	}
	entries, err := fsread.Dir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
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
// stores it. With follow, the names after a link are looked up where it
// leads, as for a path an agent wrote through it; without, the rest after
// any name that is not a directory, a link included, is kept as written.
//
// The names come from the directories themselves, not from what the
// platform or Go takes for equal names, so it holds on any file system,
// whichever case and normalization it ignores.
func (n *Names) storedBelow(dir, rel string, follow bool) (string, error) {
	if rel == "" {
		return "", nil
	}
	names := strings.Split(rel, string(filepath.Separator))
	at := dir
	for i, name := range names {
		got, mode, err := n.storedName(at, name)
		if absent(err) {
			break
		}
		if err != nil {
			return "", err
		}
		names[i] = got
		at = filepath.Join(at, got)
		if !follow && !mode.IsDir() {
			break
		}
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
func (n *Names) storedName(dir, name string) (string, fs.FileMode, error) {
	p := filepath.Join(dir, name)
	s, ok := n.stored[p]
	if !ok {
		s = n.findStored(dir, name)
		if n.stored == nil {
			n.stored = map[string]storedName{}
		}
		n.stored[p] = s
	}
	return s.name, s.mode, s.err
}

func (n *Names) findStored(dir, name string) storedName {
	target, err := os.Lstat(filepath.Join(dir, name))
	if err != nil {
		return storedName{err: err}
	}
	got, err := n.entryOf(dir, name, target)
	return storedName{got, target.Mode(), err}
}

// entryOf returns the entry of dir that name reaches, target.
func (n *Names) entryOf(dir, name string, target fs.FileInfo) (string, error) {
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

// Absent reports whether err says that nothing is at a path: the path, or
// a directory on the way to it, is not there or is not a directory. Any
// other error leaves what is there unknown, which is a failure to tell,
// never an answer.
func Absent(err error) bool { return absent(err) }

func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}
