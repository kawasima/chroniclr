package corpus

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadConfig(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	if c, err := ReadConfig(root); err != nil || c.SchemaVersion != 1 || c.Sources != nil {
		t.Fatalf("no file: %+v %v", c, err)
	}
	for _, bad := range []string{
		"schemaVersion: 2\n",
		"schemaVersion: 1\nsources:\n  github:\n    settleAfter: 7 days\n",
		"schemaVersion: 1\nsources:\n  github:\n    command: rm -rf /\n",
		"schemaVersion: 1\nsources:\n  ../x: {}\n",
	} {
		os.WriteFile(filepath.Join(root, DirName, ConfigFile), []byte(bad), 0o644)
		if _, err := ReadConfig(root); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	os.WriteFile(filepath.Join(root, DirName, ConfigFile), []byte("schemaVersion: 1\nsources:\n  github:\n    settleAfter: 3d\n"), 0o644)
	c, err := ReadConfig(root)
	if err != nil || Span(c.Sources["github"].SettleAfter, 0) != 72*time.Hour || Span(c.Sources["github"].MaxDeferral, time.Minute) != time.Minute {
		t.Fatalf("%+v %v", c, err)
	}
}
