// Package corpus loads and stores the decision corpus kept under .chroniclr/.
package corpus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/fsread"
)

// DirName is the corpus directory at the repository root.
const DirName = ".chroniclr"

// ErrNoCorpus is returned when no .chroniclr directory is found.
var ErrNoCorpus = errors.New("no .chroniclr directory found; run `chroniclr init`")

var kindDirs = map[decision.Kind]string{
	decision.KindQuestion:    "questions",
	decision.KindDecision:    "decisions",
	decision.KindReframing:   "reframings",
	decision.KindWithdrawal:  "withdrawals",
	decision.KindAnnotation:  "annotations",
	decision.KindExamination: "examinations",
}

// Kinds returns every kind of record, in a fixed order.
func Kinds() []decision.Kind {
	ks := slices.Collect(maps.Keys(kindDirs))
	slices.Sort(ks)
	return ks
}

// KindDir returns the directory (relative to the corpus dir) that holds records of kind k.
func KindDir(k decision.Kind) string { return kindDirs[k] }

// Corpus is the in-memory view of every record in .chroniclr/.
type Corpus struct {
	// Root is the repository root (the directory containing .chroniclr).
	Root         string
	Questions    map[string]*decision.Question
	Decisions    map[string]*decision.Decision
	Withdrawals  map[string]*decision.Withdrawal
	Annotations  map[string]*decision.Annotation
	Reframings   map[string]*decision.Reframing
	Examinations map[string]*decision.Examination
	// Diagnostics lists every problem found while loading and checking the
	// corpus, including files that could not be read. Loading continues past
	// unreadable files; they are left out of the corpus.
	Diagnostics []Diagnostic

	loadProblems  []Diagnostic
	lifecycle     map[string]string
	supersededBy  map[string][]string
	withdrawnBy   map[string][]string
	annotationsOf map[string][]string
	// assessed holds the verdicts on each claim, by decision and claim.
	assessed map[[2]string][]ClaimAssessment
	// answersOf and reframingsOf index decisions and reframings by
	// question, so per-question lookups do not scan the corpus.
	answersOf    map[string][]string
	reframingsOf map[string][]string
	// examinationsOf indexes examinations by source; examinationHeads
	// holds each source's heads (see projectExaminations).
	examinationsOf   map[string][]string
	examinationHeads map[string][]string
	// successors memoizes CurrentSuccessors.
	successors map[string][]string
	// diagnosticsOf indexes Diagnostics by subject.
	diagnosticsOf map[string][]int
}

// FindRoot walks up from start to the nearest directory that is the root
// of a corpus (IsRoot). start need not exist: a file about to be created
// is in the corpus above it. It walks up from where start leads, with its
// symbolic links resolved (Workdir), as the system goes up by .., never
// up the names start is spelled with: going up a path through a link goes
// up the directory holding the link instead.
func FindRoot(start string) (string, error) {
	abs, err := absolute(start)
	if err != nil {
		return "", err
	}
	dir, err := Workdir(abs)
	if err != nil {
		return "", fmt.Errorf("could not tell where the directory to find a repository from is: %w", err)
	}
	for !IsRoot(dir) {
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ErrNoCorpus
		}
		dir = parent
	}
	return dir, nil
}

// IsRoot reports whether dir is the root of a corpus: whether .chroniclr
// may be there. Only its absence (absent) is no corpus: one that is there
// but cannot be read, such as a file or a broken link, or that cannot be
// looked at, is a corpus whose records cannot be read, which loading
// reports.
func IsRoot(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, DirName))
	return !absent(err)
}

// Load reads every record under root/.chroniclr. What cannot be read, a
// file or a directory of records, becomes a problem and does not stop the
// rest from loading, so loading never fails. The result does not depend
// on the order the filesystem lists files in. It trusts nothing kept from
// an earlier load, so a check others rely on, such as validate or a
// write, reads with it; LoadCached is for readers whose answer guides.
func Load(root string) *Corpus {
	return load(root, nil)
}

// load is Load, taking from cache, unless it is nil, each record this
// build checked with the content its file has now, and adding to it every
// record found valid.
func load(root string, cache *recordCache) *Corpus {
	c := empty(root)
	loadKind(c, decision.KindQuestion, c.Questions, cache)
	loadKind(c, decision.KindDecision, c.Decisions, cache)
	loadKind(c, decision.KindWithdrawal, c.Withdrawals, cache)
	loadKind(c, decision.KindAnnotation, c.Annotations, cache)
	loadKind(c, decision.KindReframing, c.Reframings, cache)
	loadKind(c, decision.KindExamination, c.Examinations, cache)
	c.project()
	return c
}

// empty returns a corpus at root with no records, not yet projected.
func empty(root string) *Corpus {
	return &Corpus{
		Root:         root,
		Questions:    map[string]*decision.Question{},
		Decisions:    map[string]*decision.Decision{},
		Withdrawals:  map[string]*decision.Withdrawal{},
		Annotations:  map[string]*decision.Annotation{},
		Reframings:   map[string]*decision.Reframing{},
		Examinations: map[string]*decision.Examination{},
	}
}

// loadKind reads every file of kind k into into, keyed by ID, as load
// does with cache.
func loadKind[T any, PT interface {
	*T
	Record
}](c *Corpus, k decision.Kind, into map[string]PT, cache *recordCache) {
	dir := filepath.Join(c.Root, DirName, KindDir(k))
	paths, err := recordFiles(dir)
	if err != nil {
		// Every record of the kind is then unknown: a problem like a file
		// that cannot be read, which every reader already handles, not a
		// failure that leaves the reader with no corpus to check against.
		rel := filepath.ToSlash(filepath.Join(DirName, KindDir(k)))
		c.loadProblems = append(c.loadProblems, Diagnostic{Severity: SeverityError, Code: "unreadable", Path: dir,
			Violations: []string{key("unreadable", rel)},
			Message:    fmt.Sprintf("%s could not be read, so none of its records are known: %v", rel, err),
			kind:       k, cause: err})
		return
	}
	type result struct {
		path string
		read read[T, PT]
		err  error
	}
	results := make([]result, len(paths))
	// Opening files dominates load time on some systems (it is a system
	// call per file, slowed further by file system security agents), so
	// files are read in parallel. Results are kept in path order, so the
	// outcome does not depend on scheduling.
	workers := min(len(paths), 2*runtime.GOMAXPROCS(0), 32)
	next := make(chan int)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				p := paths[i]
				r, err := readRecord[T, PT](p, k, cache)
				if err == nil {
					err = checkFileID(p, idOf(r.rec))
				}
				if err != nil || !cache.keep(r.raw) {
					r.raw = nil
				}
				results[i] = result{p, r, err}
			}
		}()
	}
	for i := range paths {
		next <- i
	}
	close(next)
	wg.Wait()
	for _, r := range results {
		if r.err != nil {
			rel := filepath.ToSlash(filepath.Join(DirName, KindDir(k), filepath.Base(r.path)))
			c.loadProblems = append(c.loadProblems, Diagnostic{Severity: SeverityError, Code: "unreadable", Path: r.path,
				Subjects: []string{strings.TrimSuffix(filepath.Base(r.path), ".yaml")},
				// The content is part of the violation: a file broken in a
				// new way is a new problem.
				Violations: []string{key("unreadable", rel, r.read.short())},
				Message:    fmt.Sprintf("%s could not be read: %v", rel, r.err),
				kind:       k, cause: r.err})
			continue
		}
		into[idOf(r.read.rec)] = r.read.rec
		cache.add(k, *r.read.sum, r.read.raw, r.read.fromCache)
	}
}

func idOf(v any) string {
	switch r := v.(type) {
	case *decision.Decision:
		return r.ID
	case *decision.Question:
		return r.ID
	case *decision.Withdrawal:
		return r.ID
	case *decision.Annotation:
		return r.ID
	case *decision.Reframing:
		return r.ID
	case *decision.Examination:
		return r.ID
	}
	panic(fmt.Sprintf("unknown record type %T", v))
}

func recordFiles(dir string) ([]string, error) {
	entries, err := fsread.Dir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		// Windows reports a file where the directory, or the directory
		// of records above it, belongs as missing. Only nothing there, in
		// a directory of records, means there are no records of this kind.
		if _, serr := os.Lstat(dir); serr == nil {
			return nil, fmt.Errorf("%s is not a directory", dir)
		}
		if fi, serr := os.Stat(filepath.Dir(dir)); serr != nil || !fi.IsDir() {
			return nil, fmt.Errorf("%s is not a directory", filepath.Dir(dir))
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		out = append(out, filepath.Join(dir, e.Name()))
	}
	sort.Strings(out)
	return out, nil
}

// read is what reading a record file found.
type read[T any, PT interface {
	*T
	Record
}] struct {
	rec PT
	// sum is the SHA-256 of the file's content, nil when the file could
	// not be read.
	sum *[sha256.Size]byte
	// raw is the JSON rec was decoded from, kept only for a cache, and
	// fromCache whether it was taken from there.
	raw       []byte
	fromCache bool
}

// short names the file's content in a violation: what a file broken in a
// new way is, and nothing for a file that could not be read.
func (r read[T, PT]) short() string {
	if r.sum == nil {
		return ""
	}
	return hex.EncodeToString(r.sum[:8])
}

// readRecord decodes the record at path. A record that cache holds for
// the file's content, checked under this build, is decoded from there
// without being checked again.
func readRecord[T any, PT interface {
	*T
	Record
}](path string, k decision.Kind, cache *recordCache) (read[T, PT], error) {
	var r read[T, PT]
	data, err := fsread.File(path)
	if err != nil {
		return r, err
	}
	sum := sha256.Sum256(data)
	r.sum = &sum
	if raw := cache.lookup(k, sum); raw != nil {
		r.rec = PT(new(T))
		if json.Unmarshal(raw, r.rec) == nil {
			r.raw, r.fromCache = raw, true
			return r, nil
		}
	}
	r.rec = PT(new(T))
	g, err := ParseYAML(data)
	if err != nil {
		return r, err
	}
	raw, err := decodeRecord(k, g, r.rec)
	if cache != nil {
		r.raw = raw
	}
	return r, err
}

func checkFileID(path, id string) error {
	if want := strings.TrimSuffix(filepath.Base(path), ".yaml"); want != id {
		return fmt.Errorf("id %q does not match file name %q", id, want)
	}
	return nil
}

// Lookup resolves a full ID or a unique prefix of one.
func (c *Corpus) Lookup(ref string) (*decision.Decision, error) {
	ref = strings.ToUpper(strings.TrimSpace(ref))
	if !strings.HasPrefix(ref, "D-") || len(ref) < 4 {
		return nil, fmt.Errorf("decision id %q is too short; give at least two characters after D-", ref)
	}
	if d, ok := c.Decisions[ref]; ok {
		return d, nil
	}
	var found []*decision.Decision
	for id, d := range c.Decisions {
		if strings.HasPrefix(id, ref) {
			found = append(found, d)
		}
	}
	// A decision that could not be read is still a decision the prefix may
	// name: not found and could not be read are different answers, and a
	// prefix is only unique if it is unique among both.
	var unreadable []Diagnostic
	for _, d := range c.unreadable(decision.KindDecision) {
		// A directory that could not be read may hold any ID.
		if len(d.Subjects) == 0 || strings.HasPrefix(d.Subjects[0], ref) {
			unreadable = append(unreadable, d)
		}
	}
	switch {
	case len(found) == 1 && len(unreadable) == 0:
		return found[0], nil
	case len(found) == 0 && len(unreadable) == 1:
		d := unreadable[0]
		if len(d.Subjects) == 0 {
			return nil, fmt.Errorf("decision %s may exist but could not be read: %w", ref, d.cause)
		}
		return nil, fmt.Errorf("decision %s exists but could not be read: %w", d.Subjects[0], d.cause)
	case len(found) == 0:
		return nil, fmt.Errorf("decision %s not found", ref)
	case len(unreadable) > 0:
		return nil, fmt.Errorf("decision prefix %s is ambiguous (%d matches, %d of them could not be read)", ref, len(found)+len(unreadable), len(unreadable))
	default:
		return nil, fmt.Errorf("decision prefix %s is ambiguous (%d matches)", ref, len(found))
	}
}
