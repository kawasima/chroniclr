package worktree

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/kawasima/chroniclr/internal/fsread"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// A Text is what one side of a Change holds, as Git stores it: the object
// ID and the content of a regular file, or neither where the side holds
// no regular file. Data is nil, with ID kept, for a file larger than the
// limit it was read with.
type Text struct {
	ID   string
	Data []byte
}

// A Change is a path where the working tree, as Git would store each of
// its files now, holds something else than a commit.
type Change struct {
	Path          string
	Before, After Text
}

// Stored compares the whole working tree dir is in with the commit base:
// what each of its files holds as Git would store it now, by Git's rules
// of what a file holds, whatever the index says of whether Git need look
// at it. The error is *Incomplete when a place could not be read, or the
// repository lacks an object a side holds; the changes found are returned
// with it.
//
// Git stores the files itself, as git add would, into a copy of the index:
// what it takes from the index to decide what a file holds, a mode such as
// that of a symbolic link checked out as a file, or the line endings of
// what the index holds, stays Git's to decide, and the files observed are
// those the index tracks and those the status lists as untracked; a file
// the index holds under another spelling than the directory stores is
// stored under the index's, by the rules of attributes for that name. What the
// index says only to spare Git looking is put aside first: no entry is
// left assumed unchanged, and none skipped in the working tree where the
// working tree holds something there. A file the working tree does not
// hold because the index skips it, as a sparse checkout leaves it out, and
// a place that could not be read, are left as the index holds them. A
// file whose rules or filter changed without the file is not stored again,
// since Git takes it to be as it was.
//
// Nothing of the repository changes but the times of objects it already
// holds, which Git freshens when it stores one again: the index is a copy,
// and the objects Git stores are put in a temporary directory, which sees
// the repository's.
func Stored(ctx context.Context, dir, base string, limit int) ([]Change, error) {
	top, _, err := locate(dir)
	if err != nil {
		return nil, err
	}
	s, err := take(ctx, top, "", nil)
	if err != nil {
		return nil, err
	}
	changes, err := s.stored(base, limit)
	s.over()
	if err != nil {
		return nil, err
	}
	if len(s.Unknown) > 0 {
		return changes, &Incomplete{Unknown: maps.Clone(s.Unknown)}
	}
	return changes, nil
}

func (s *Snapshot) stored(base string, limit int) ([]Change, error) {
	tmp, err := os.MkdirTemp("", "chroniclr-stored-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	objects := filepath.Join(tmp, "objects")
	if err := os.Mkdir(objects, 0o700); err != nil {
		return nil, err
	}
	own, err := s.gitPath("objects")
	if err != nil {
		return nil, err
	}
	ownIndex, err := s.gitPath("index")
	if err != nil {
		return nil, err
	}
	index := filepath.Join(tmp, "index")
	if err := copyIndex(ownIndex, index); err != nil {
		return nil, err
	}
	env := []string{"GIT_INDEX_FILE=" + index, "GIT_OBJECT_DIRECTORY=" + objects, "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + alternate(own)}
	run := func(stdin string, args ...string) ([]byte, error) {
		return s.gitWith(env, strings.NewReader(stdin), args...)
	}
	// The status tells a file changed by its stat data, without reading
	// it, so a dirty file Git is to store is first opened: one that cannot
	// be read is unknown, and the rest of the tree is stored.
	for rel := range s.Dirty {
		if fi, _, _, err := s.examined(rel); err == nil && fi.Mode().IsRegular() && !s.unknown(rel) {
			f, err := fsread.Open(filepath.Join(s.Top, filepath.FromSlash(rel)), fi)
			if err != nil {
				s.hide(rel, err)
				continue
			}
			f.Close()
		}
	}
	// What spares Git looking is put aside, and what could not be read is
	// left as the index holds it: an entry in conflict, which cannot be
	// marked, is taken out. update-index changes one mark a run.
	var assumed, skipped, keep, drop strings.Builder
	for rel := range s.indexed {
		tag := s.tags[rel]
		switch {
		case s.unknown(rel) && tag == "M":
			drop.WriteString(rel + "\x00")
			continue
		case s.unknown(rel):
			keep.WriteString(rel + "\x00")
			continue
		case tag == "" || tag == "M":
			continue
		}
		if tag != strings.ToUpper(tag) {
			assumed.WriteString(rel + "\x00")
		}
		if _, err := s.stat(rel); err == nil && strings.ToUpper(tag) == "S" {
			skipped.WriteString(rel + "\x00")
		}
	}
	for _, step := range []struct {
		names *strings.Builder
		flag  string
	}{
		{&assumed, "--no-assume-unchanged"},
		{&skipped, "--no-skip-worktree"},
		{&keep, "--assume-unchanged"},
		{&drop, "--force-remove"},
	} {
		if step.names.Len() > 0 {
			if _, err := run(step.names.String(), "update-index", "-z", step.flag, "--stdin"); err != nil {
				return nil, err
			}
		}
	}
	// --sparse: Git 2.34 leaves a path outside the sparse checkout as the
	// index holds it without, whether it is skipped or not.
	if _, err := run("", "add", "-u", "--sparse"); err != nil {
		return nil, err
	}
	// The untracked files, but for one the index holds under another name,
	// which Git, taking no two names for one, lists apart.
	var untracked strings.Builder
	for rel := range s.untracked {
		if !s.unknown(rel) && len(others(s, s, "indexed", s.indexed, rel)) == 0 {
			untracked.WriteString(rel + "\x00")
		}
	}
	if untracked.Len() > 0 {
		if _, err := run(untracked.String(), "add", "--sparse", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return nil, err
		}
	}
	out, err := run("", "diff-index", "--cached", "-z", "--no-abbrev", base)
	if err != nil {
		return nil, err
	}
	// :mode mode object object status NUL path NUL, for each path.
	var changes []Change
	var ids []string
	parts := strings.Split(string(out), "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		f := strings.Fields(strings.TrimPrefix(parts[i], ":"))
		if len(f) < 5 {
			return nil, fmt.Errorf("git diff-index: %q", parts[i])
		}
		c := Change{Path: parts[i+1], Before: regular(f[0], f[2]), After: regular(f[1], f[3])}
		if c.Before.ID == "" && c.After.ID == "" {
			continue
		}
		for _, id := range []string{c.Before.ID, c.After.ID} {
			if id != "" {
				ids = append(ids, id)
			}
		}
		changes = append(changes, c)
	}
	data, missing, err := read(run, ids, limit)
	if err != nil {
		return nil, err
	}
	for i := range changes {
		c := &changes[i]
		c.Before.Data, c.After.Data = data[c.Before.ID], data[c.After.ID]
		if missing[c.Before.ID] || missing[c.After.ID] {
			s.hide(c.Path, errors.New("the repository does not hold what it stored there"))
		}
	}
	return changes, nil
}

// regular returns the side of a change an entry of mode holding id is: a
// regular file, or none, as a symbolic link, a submodule or nothing is.
func regular(mode, id string) Text {
	if mode != "100644" && mode != "100755" {
		return Text{}
	}
	return Text{ID: id}
}

// read returns the content of each object of ids no larger than limit,
// and which of them the repository does not hold. Objects are named by ID,
// never by path. Which are missing, or larger than limit, rev-list says
// without fetching, naming each it holds and ~ before each left out: one
// it does not name it does not hold. cat-file would try to fetch an object
// a partial clone lacks, and fail, being allowed no transport (gitcmd).
func read(run func(string, ...string) ([]byte, error), ids []string, limit int) (map[string][]byte, map[string]bool, error) {
	data, missing := map[string][]byte{}, map[string]bool{}
	if len(ids) == 0 {
		return data, missing, nil
	}
	for _, id := range ids {
		missing[id] = true
	}
	out, err := run(strings.Join(slices.Collect(maps.Keys(missing)), "\n")+"\n", "rev-list", "--objects", "--no-walk",
		"--missing=print", "--ignore-missing", "--filter=blob:limit="+strconv.Itoa(limit+1), "--filter-provided-objects",
		"--filter-print-omitted", "--stdin")
	if err != nil {
		return nil, nil, err
	}
	var small []string
	for _, line := range strings.Split(string(out), "\n") {
		switch id := strings.TrimSpace(line); {
		case id == "" || id[0] == '?':
		case id[0] == '~':
			delete(missing, id[1:])
		default:
			delete(missing, id)
			small = append(small, id)
		}
	}
	if len(small) == 0 {
		return data, missing, nil
	}
	out, err = run(strings.Join(small, "\n")+"\n", "cat-file", "--batch")
	if err != nil {
		return nil, nil, err
	}
	// object SP type SP size LF content LF, for each object.
	r := bufio.NewReader(bytes.NewReader(out))
	for range small {
		head, err := r.ReadString('\n')
		if err != nil {
			return nil, nil, fmt.Errorf("git cat-file: %v", err)
		}
		f := strings.Fields(head)
		if len(f) != 3 {
			return nil, nil, fmt.Errorf("git cat-file: %q", head)
		}
		n, err := strconv.Atoi(f[2])
		if err != nil {
			return nil, nil, fmt.Errorf("git cat-file: %q", head)
		}
		content := make([]byte, n+1)
		if _, err := io.ReadFull(r, content); err != nil {
			return nil, nil, fmt.Errorf("git cat-file: %v", err)
		}
		data[f[0]] = content[:n]
	}
	return data, missing, nil
}

// alternate writes dir as an entry of GIT_ALTERNATE_OBJECT_DIRECTORIES,
// whose entries are separated as PATH is, quoted as C quotes a string
// where it holds the separator or starts with a quote.
// gitPath returns the absolute path of name in the Git directory, as Git
// would use it, asked for alone: a path may hold a line break, so Git's
// answer is one path and its last line break.
func (s *Snapshot) gitPath(name string) (string, error) {
	out, err := s.git("rev-parse", "--path-format=absolute", "--git-path", name)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

// copyIndex copies the index at from, if there is one, to to, with its
// modification time, both read from one open file, so of one index. Git
// takes an entry whose file changed no earlier than the index was written
// to say nothing of what the file holds, and reads the file: a copy dated
// now would have Git trust what the user's index does not.
func copyIndex(from, to string) error {
	f, err := fsread.Open(from, nil)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	held, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	if err := os.WriteFile(to, held, 0o600); err != nil {
		return err
	}
	return os.Chtimes(to, fi.ModTime(), fi.ModTime())
}

func alternate(dir string) string {
	if !strings.ContainsRune(dir, os.PathListSeparator) && !strings.HasPrefix(dir, `"`) {
		return dir
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(dir) + `"`
}
