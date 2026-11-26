//go:build !unix

package sourcecheck

import "io/fs"

// linkCount is unknown off Unix; the server-side bundle validator still rejects
// hard links in the archive.
func linkCount(fs.FileInfo) uint64 { return 1 }
