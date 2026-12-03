package agent

import "sync/atomic"

// File tool identity. The confined file tools (filetools.go) and the ingest tools
// open the paths the agent names inside the server process, which is root in the
// Docker image. With the executor privilege drop active (server/execpriv.go) the
// server sets the executor identity here. The server first opens the code-selected,
// symlink-checked run-directory root; each model-selected path below that root then
// reaches the file system as this uid and gid, with that gid as its only group. The
// kernel therefore checks every file open/create/read against the executor's rights
// on top of os.Root confinement, without requiring the executor to list the data
// root itself. Linux only; see filetools_identity_linux.go.

// FileToolIdentity is the uid and gid the file tools access files as.
type FileToolIdentity struct{ UID, GID uint32 }

var fileToolIdentity atomic.Pointer[FileToolIdentity]

// SetFileToolIdentity sets the identity of the file tools; nil restores the
// server's own identity.
func SetFileToolIdentity(id *FileToolIdentity) { fileToolIdentity.Store(id) }

// FileToolIdentitySupported reports whether the file tools can run as another
// identity on this platform.
func FileToolIdentitySupported() bool { return fileIdentitySupported }

// RunAsFileToolIdentity runs fn with the file tool identity, or directly when none
// is set. When it returns an error, fn did not run.
func RunAsFileToolIdentity(fn func()) error {
	id := fileToolIdentity.Load()
	if id == nil {
		fn()
		return nil
	}
	return runWithFileIdentity(*id, fn)
}
