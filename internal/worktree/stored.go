package worktree

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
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
// what each of its files holds as Git would store it now, through the
// repository's attributes and filters, whatever the index says of it.
// Nothing is written to the repository: the files are put in a throwaway
// index, and a file the repository holds no object for is stored in a
// throwaway object directory, which sees the repository's objects. The
// error is *Incomplete when a place could not be read, or the repository
// lacks an object a side holds; the changes found are returned with it.
//
// The throwaway index starts as HEAD and takes in the working tree's
// files that may hold something else: the dirty files and every name
// the index gives each of them (others). A name is a regular file of the
// tree only as the directory stores it, reached through no symbolic link
// (spells): any other name of the file, or of something else or nothing,
// is taken out of the index. A file a sparse checkout leaves out of the
// working tree is HEAD's. A file whose rules or filter changed without
// the file is not taken in, since Git does not find it dirty.
func Stored(dir, base string, limit int) ([]Change, error) {
	top, _, err := locate(dir)
	if err != nil {
		return nil, err
	}
	s, err := take(top, "", nil)
	if err != nil {
		return nil, err
	}
	changes, err := s.stored(base, limit)
	if err != nil {
		return nil, err
	}
	if len(s.Unknown) > 0 {
		return changes, &Incomplete{Unknown: maps.Clone(s.Unknown)}
	}
	return changes, nil
}

func (s *Snapshot) stored(base string, limit int) ([]Change, error) {
	gone, kept := map[string]bool{}, map[string]string{}
	for rel := range s.Dirty {
		for _, k := range append(others(s, s, "headed", s.headed, rel), rel) {
			switch fi, ok := s.spells(k); {
			case s.unknown(k):
			case ok && fi.Mode().IsRegular():
				kept[k] = "100644"
				if fi.Mode()&0o100 != 0 {
					kept[k] = "100755"
				}
			case !s.sparse[k] || ok:
				gone[k] = true
			}
		}
	}
	tmp, err := os.MkdirTemp("", "chroniclr-stored-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	objects := filepath.Join(tmp, "objects")
	if err := os.Mkdir(objects, 0o700); err != nil {
		return nil, err
	}
	own, err := git(s.Top, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return nil, err
	}
	index, objectsHere := "GIT_INDEX_FILE="+filepath.Join(tmp, "index"), "GIT_OBJECT_DIRECTORY="+objects
	env := []string{index, objectsHere, "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + alternate(strings.TrimSuffix(string(own), "\n"))}
	run := func(stdin string, args ...string) ([]byte, error) {
		return gitWith(s.Top, env, strings.NewReader(stdin), args...)
	}
	// hash-object reads no index, so Git takes the rules of attributes from
	// the working tree alone, as it holds them now; update-index --add would
	// take those of a .gitattributes gone from the working tree from the
	// index. The files are stored where Git sees none of the repository's
	// objects: storing one the repository holds would freshen it.
	names := slices.Sorted(maps.Keys(kept))
	hashed, err := hash(func(stdin string, args ...string) ([]byte, error) {
		return gitWith(s.Top, []string{index, objectsHere}, strings.NewReader(stdin), args...)
	}, names)
	if err != nil {
		return nil, err
	}
	if s.Head != "" {
		if _, err := run("", "read-tree", s.Head); err != nil {
			return nil, err
		}
	}
	// Names that are no file now are taken out, and files put in; Git
	// replaces an entry in the way of one put in, as a file where a
	// directory was.
	const none = "0000000000000000000000000000000000000000"
	var entries strings.Builder
	for _, rel := range slices.Sorted(maps.Keys(gone)) {
		fmt.Fprintf(&entries, "0 %s\t%s\x00", none, rel)
	}
	for _, rel := range names {
		fmt.Fprintf(&entries, "%s %s\t%s\x00", kept[rel], hashed[rel], rel)
	}
	if entries.Len() > 0 {
		if _, err := run(entries.String(), "update-index", "-z", "--index-info"); err != nil {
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

// hash stores what each of names, files of the tree, holds as Git would
// store it, and returns the object IDs. A name is given on a line of its
// own where it holds no line break, and as an argument where it does.
func hash(run func(string, ...string) ([]byte, error), names []string) (map[string]string, error) {
	args := []string{"hash-object", "-w"}
	ids := map[string]string{}
	var lines, apart []string
	for _, rel := range names {
		if strings.ContainsAny(rel, "\r\n") {
			apart = append(apart, rel)
		} else {
			lines = append(lines, rel)
		}
	}
	for i, batch := range [][]string{lines, apart} {
		if len(batch) == 0 {
			continue
		}
		var out []byte
		var err error
		if i == 0 {
			out, err = run(strings.Join(batch, "\n")+"\n", append(args, "--stdin-paths")...)
		} else {
			out, err = run("", append(append(args, "--"), batch...)...)
		}
		if err != nil {
			return nil, err
		}
		got := strings.Fields(string(out))
		if len(got) != len(batch) {
			return nil, fmt.Errorf("git hash-object: %d objects for %d files", len(got), len(batch))
		}
		for j, rel := range batch {
			ids[rel] = got[j]
		}
	}
	return ids, nil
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
// never by path, which may hold a line break. Which are missing, or
// larger than limit, rev-list says: cat-file would try to fetch an object
// a partial clone lacks, and fail, being allowed no transport (gitcmd).
func read(run func(string, ...string) ([]byte, error), ids []string, limit int) (map[string][]byte, map[string]bool, error) {
	data, missing := map[string][]byte{}, map[string]bool{}
	if len(ids) == 0 {
		return data, missing, nil
	}
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	out, err := run(strings.Join(ids, "\n")+"\n", "rev-list", "--objects", "--no-walk", "--missing=print",
		"--filter=blob:limit="+strconv.Itoa(limit+1), "--filter-provided-objects", "--filter-print-omitted", "--stdin")
	if err != nil {
		return nil, nil, err
	}
	// object, ?object for one missing, or ~object for one left out, each
	// on a line of its own.
	var small []string
	for _, line := range strings.Split(string(out), "\n") {
		switch line = strings.TrimSpace(line); {
		case line == "" || line[0] == '~':
		case line[0] == '?':
			missing[line[1:]] = true
		default:
			small = append(small, line)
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

// spells returns what is at rel, a path of the tree as its directories
// store it: each name is the entry its directory holds, and none on the
// way is a symbolic link (stat), so that no file is read out of the tree
// and one file is put in under one name.
func (s *Snapshot) spells(rel string) (fs.FileInfo, bool) {
	fi, err := s.stat(rel)
	if err != nil {
		return nil, false
	}
	dir := "."
	for _, name := range strings.Split(rel, "/") {
		if e, ok := s.entry(dir, name); !ok || e != name {
			return nil, false
		}
		dir = path.Join(dir, name)
	}
	return fi, true
}

// alternate writes dir as an entry of GIT_ALTERNATE_OBJECT_DIRECTORIES,
// whose entries are separated as PATH is, quoted as C quotes a string
// where it holds the separator or starts with a quote.
func alternate(dir string) string {
	if !strings.ContainsRune(dir, os.PathListSeparator) && !strings.HasPrefix(dir, `"`) {
		return dir
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(dir) + `"`
}
