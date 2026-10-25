package rootfsimage

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// The package's refusals. Each Error() is its approved sentence from the
// rootfs copy deck (docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md),
// so carlos ship can print it as it is.

// ArchError refuses an image whose config names a platform other than
// linux/arm64 (RFS-1-C45).
type ArchError struct{ Platform string }

func (e ArchError) Error() string {
	return fmt.Sprintf("this image is built for %s, and boxes run linux/arm64. rebuild it for linux/arm64, for example with docker buildx build --platform linux/arm64", shown(e.Platform))
}

// NoArm64Error refuses an image index none of whose images is linux/arm64
// (RFS-1-C46). Platforms are the ones it has, in the index's order.
type NoArm64Error struct{ Platforms []string }

func (e NoArm64Error) Error() string {
	ps := make([]string, len(e.Platforms))
	for i, p := range e.Platforms {
		ps[i] = shown(p)
	}
	return fmt.Sprintf("this image has no linux/arm64 variant (it has %s). rebuild it for linux/arm64, for example with docker buildx build --platform linux/arm64", strings.Join(ps, ", "))
}

// NotAnImageError refuses a source that is neither an OCI layout, a save
// archive nor a directory (RFS-1-C50).
type NotAnImageError struct{ Source string }

func (e NotAnImageError) Error() string {
	return fmt.Sprintf("%s is not an OCI image, a docker save archive or a directory", shown(e.Source))
}

// UnsafePathError refuses a layer entry whose name leaves the root
// (RFS-1-C51). Path is the name as the layer gives it.
type UnsafePathError struct{ Path string }

func (e UnsafePathError) Error() string {
	return fmt.Sprintf("the image has an entry outside its root (%s), so it was not shipped", shown(e.Path))
}

// LinkError refuses a hardlink whose target is not a regular file of the
// tree (RFS-1-C53).
type LinkError struct{ Path, Target string }

func (e LinkError) Error() string {
	return fmt.Sprintf("the image links %s to %s, which is not a file in the image", shown(e.Path), shown(e.Target))
}

// SymlinkChainError refuses a path whose symlinks do not resolve within
// maxLinks, a chain or a loop (RFS-1-C90). Path is the path being resolved.
type SymlinkChainError struct{ Path string }

func (e SymlinkChainError) Error() string {
	return fmt.Sprintf("the image path %s follows more than 40 symlinks, so it was not shipped", shown(e.Path))
}

// MountPointError refuses an image that has a file or a symlink where boxes
// mount a directory (RFS-1-C52). Path is the mount point or the parent of
// one, and Type is "file" or "symlink".
type MountPointError struct{ Path, Type string }

func (e MountPointError) Error() string {
	return fmt.Sprintf("the image has %s as a %s, and boxes mount a directory there. remove it from the image", shown(e.Path), e.Type)
}

// ProgramArchError refuses a directory holding a program built for another
// platform (RFS-1-C47). Platform is such as "linux/amd64" or "macOS".
type ProgramArchError struct{ Path, Platform string }

func (e ProgramArchError) Error() string {
	return fmt.Sprintf("%s is a program built for %s, and boxes run linux/arm64. build the directory's programs for linux/arm64", shown(e.Path), shown(e.Platform))
}

// ManyImagesError refuses a source (a save archive or an OCI layout) holding
// more than one image (RFS-1-C55).
type ManyImagesError struct{ N int }

func (e ManyImagesError) Error() string {
	return fmt.Sprintf("the source holds %d images. keep one image and ship that", e.N)
}

// DigestError refuses a blob (a layer, manifest, config or index) whose
// bytes do not match its descriptor's digest or size (RFS-1-C78). Digest is
// "sha256:<hex>".
type DigestError struct{ Digest string }

func (e DigestError) Error() string {
	return fmt.Sprintf("the image data %s does not match its digest, so it was not shipped", shown(e.Digest))
}

// ImageTooLargeError refuses an image that grows past the bytes one
// release can carry (release.MaxRootfsBytes) while it is written
// (RFS-1-C86). Writing stops there, so a directory source read in place
// cannot fill the disk.
type ImageTooLargeError struct{}

func (ImageTooLargeError) Error() string {
	return "the rootfs image is over 2 GiB, the most one release can carry. make the image smaller and ship again"
}

// FileTooLargeError refuses a regular file larger than an image can be
// (RFS-1-C87), before anything is written: the writer holds one file's
// bytes in memory at a time.
type FileTooLargeError struct{ Path string }

func (e FileTooLargeError) Error() string {
	return fmt.Sprintf("%s is over 2 GiB, the largest file a rootfs image can hold. make it smaller and ship again", shown(e.Path))
}

// ImageEnvError refuses an image whose config sets a name the platform keeps
// for itself (RFS-1-C54). Name is the variable, such as CARLOS_DB.
type ImageEnvError struct{ Name string }

func (e ImageEnvError) Error() string {
	return fmt.Sprintf("the image sets %s in its environment. names that start with CARLOS_ belong to the platform, so remove it from the image", shown(e.Name))
}

// CommandError refuses a process whose command the image does not have
// (RFS-1-C48). Process is the process's name and Command its first word as
// declared.
type CommandError struct{ Process, Command string }

func (e CommandError) Error() string {
	return fmt.Sprintf("the %s process runs %s, which the image does not have. commands are looked up in the process's PATH, or from its working_dir when they contain a slash", shown(e.Process), shown(e.Command))
}

// errTooLarge is what every refusal of a source past the tree's bounds is
// (errors.Is): maxBytes, maxHeaders, the decoded layer bytes, the index
// entries, a blob or a JSON document past its size, an archive's entries.
// carlos ship's own size refusal (RFS-1-C43) speaks for the built image;
// these stop a decompression bomb before the spool fills the disk. Its own
// text is never printed: each refusal is a tooLargeError with its sentence.
var errTooLarge = errors.New("rootfsimage: the image is too large to flatten")

// tooLargeError is one of errTooLarge's refusals, its text the sentence.
type tooLargeError struct{ msg string }

func (e tooLargeError) Error() string      { return e.msg }
func (tooLargeError) Is(target error) bool { return target == errTooLarge }

// tooManyEntriesError: a tree of more than n entries, counted as they are
// created, the parents a name implies included (RFS-1-C91).
func tooManyEntriesError(n int) error {
	return tooLargeError{fmt.Sprintf("the image has more than %d entries, so it was not shipped", n)}
}

// layersTooLargeError: layers that decode to more bytes than the bound, or
// whose names and link targets would have the tree retain more than
// maxMetaBytes (RFS-1-C92).
func layersTooLargeError() error {
	return tooLargeError{"the image's layers are too large, so it was not shipped"}
}

// filesTooLargeError: files that pass n bytes in all (RFS-1-C93).
func filesTooLargeError(n int64) error {
	return tooLargeError{fmt.Sprintf("the image's files are over %d bytes, so it was not shipped", n)}
}

// tooManyIndexEntriesError: indexes listing more than n descriptors
// (RFS-1-C94).
func tooManyIndexEntriesError(n int) error {
	return tooLargeError{fmt.Sprintf("the image lists more than %d index entries, so it was not shipped", n)}
}

// blobTooLargeError: a blob of size bytes, over max (RFS-1-C95).
func blobTooLargeError(digest string, size, max int64) error {
	return tooLargeError{fmt.Sprintf("the image data %s is %d bytes, over the %d-byte limit", shown(digest), size, max)}
}

// jsonTooLargeError: a layout or archive file of size bytes, over max
// (RFS-1-C96).
func jsonTooLargeError(name string, size, max int64) error {
	return tooLargeError{fmt.Sprintf("the image file %s is %d bytes, over the %d-byte limit", shown(name), size, max)}
}

// archiveTooManyEntriesError: an archive of more than n entries
// (RFS-1-C97).
func archiveTooManyEntriesError(n int) error {
	return tooLargeError{fmt.Sprintf("the archive has more than %d entries, so it was not shipped", n)}
}

// shown is s as the sentences print it: as it is when every rune is
// printable, else quoted, so a name in an image cannot drive the terminal.
func shown(s string) string {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return strconv.Quote(s)
		}
	}
	return s
}
