package corpus

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/kawasima/chroniclr/internal/decision"
)

// ErrExists is returned when a record file with the same ID already exists.
var ErrExists = errors.New("record already exists")

// Create publishes a new record file for id under root/.chroniclr. It never
// overwrites: the content is written to a temporary file and hard-linked into
// place, which fails if the target exists. A half-written file is never
// visible under its final name.
func Create(root, id string, v any) (string, error) {
	k, ok := decision.ParseID(id)
	if !ok {
		return "", fmt.Errorf("invalid id %q", id)
	}
	data, err := EncodeYAML(v)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, DirName, KindDir(k))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-"+id+"-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	final := filepath.Join(dir, id+".yaml")
	if err := os.Link(tmp.Name(), final); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("%s: %w", final, ErrExists)
		}
		return "", err
	}
	return final, nil
}

// CreateNew generates a fresh ID of kind k, lets build fill the record with
// it, and publishes the record. On the unlikely ID collision it retries.
func CreateNew(root string, k decision.Kind, build func(id string) any) (string, string, error) {
	for range 5 {
		id, err := decision.NewID(k)
		if err != nil {
			return "", "", err
		}
		path, err := Create(root, id, build(id))
		if errors.Is(err, ErrExists) {
			continue
		}
		return id, path, err
	}
	return "", "", errors.New("could not allocate a unique id")
}
