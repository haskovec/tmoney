package db

import "fmt"

// FileNotFoundError indicates the database file doesn't exist.
type FileNotFoundError struct {
	Path string
}

func (e *FileNotFoundError) Error() string {
	return fmt.Sprintf("file not found: %s", e.Path)
}

// FileExistsError indicates the file already exists when trying to create.
type FileExistsError struct {
	Path string
}

func (e *FileExistsError) Error() string {
	return fmt.Sprintf("file already exists: %s", e.Path)
}

// HomeUnknownError indicates a path that starts with "~" when the home
// folder is not known (no $HOME, or no %USERPROFILE% on Windows). The path
// cannot be expanded, and read as it is, it names a folder "~" in the working
// folder, which no user means.
type HomeUnknownError struct {
	Path string
	Err  error
}

func (e *HomeUnknownError) Error() string {
	return fmt.Sprintf("cannot expand %q: the home folder is not known: %v", e.Path, e.Err)
}

func (e *HomeUnknownError) Unwrap() error { return e.Err }

// InvalidFileError indicates the file is not a valid TMoney database.
type InvalidFileError struct {
	Path   string
	Reason string
}

func (e *InvalidFileError) Error() string {
	return fmt.Sprintf("not a valid TMoney file: %s (%s)", e.Path, e.Reason)
}

// CorruptedFileError indicates the database file appears to be corrupted.
type CorruptedFileError struct {
	Path string
	Err  error
}

func (e *CorruptedFileError) Error() string {
	return fmt.Sprintf("file appears to be corrupted: %s (%v)", e.Path, e.Err)
}

func (e *CorruptedFileError) Unwrap() error {
	return e.Err
}

// UnreadableFileError indicates that this process cannot read the file, such
// as for lack of permission. The file itself can be a good database. Its text
// is that of Err, an os error, which names the file and the reason.
type UnreadableFileError struct {
	Path string
	Err  error
}

func (e *UnreadableFileError) Error() string {
	return e.Err.Error()
}

func (e *UnreadableFileError) Unwrap() error {
	return e.Err
}

// LockedFileError indicates that another process has the file open, so DuckDB
// cannot attach it (see IsLockedElsewhere). The file itself can be a good
// database. Its text is that of Err, which names the file and, on POSIX, the
// process.
type LockedFileError struct {
	Path string
	Err  error
}

func (e *LockedFileError) Error() string {
	return e.Err.Error()
}

func (e *LockedFileError) Unwrap() error {
	return e.Err
}

// DatabaseError is a general database operation error.
type DatabaseError struct {
	Op  string
	Err error
}

func (e *DatabaseError) Error() string {
	return fmt.Sprintf("database error during %s: %v", e.Op, e.Err)
}

func (e *DatabaseError) Unwrap() error {
	return e.Err
}

// MetadataNotFoundError indicates a metadata key doesn't exist.
type MetadataNotFoundError struct {
	Key string
}

func (e *MetadataNotFoundError) Error() string {
	return fmt.Sprintf("metadata key not found: %s", e.Key)
}

// VersionMismatchError indicates the file was created with a newer version.
type VersionMismatchError struct {
	FileVersion int
	AppVersion  int
}

func (e *VersionMismatchError) Error() string {
	return fmt.Sprintf("file was created with a newer version of TMoney (file: v%d, app: v%d)", e.FileVersion, e.AppVersion)
}
