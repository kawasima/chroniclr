package fsread

import "testing"

// Links and junctions stand for another name; deduplicated and cloud
// files are files read through a filter.
func TestNameSurrogatesAreLinksAndJunctions(t *testing.T) {
	for tag, is := range map[uint32]bool{
		0xA000000C: true,  // IO_REPARSE_TAG_SYMLINK
		0xA0000003: true,  // IO_REPARSE_TAG_MOUNT_POINT
		0x80000013: false, // IO_REPARSE_TAG_DEDUP
		0x9000601A: false, // IO_REPARSE_TAG_CLOUD_6
	} {
		if nameSurrogate(tag) != is {
			t.Errorf("%#x: %v", tag, !is)
		}
	}
}
