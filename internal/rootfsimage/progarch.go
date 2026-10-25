package rootfsimage

import (
	"debug/elf"
	"encoding/binary"
	"io"
	"strings"
)

// CheckProgramsArch refuses a tree holding a program built for something
// other than linux/arm64: a regular file with an exec bit that is an ELF of
// another machine, or a Mach-O executable. The first one in path order is
// ProgramArchError.
//
// It is for a directory source only. An OCI image's config says what it is
// built for and is believed (OpenLayout refuses the wrong one), and an image
// can carry another platform's prebuilt files it never runs, a Rails app's
// gems for one. A directory has no config, so its programs are all it can
// be judged by.
func CheckProgramsArch(t *Tree) error {
	for _, e := range t.Entries() {
		if e.Type != TypeFile || e.Mode&0o111 == 0 {
			continue
		}
		head, err := t.head(e)
		if err != nil {
			return err
		}
		if platform := foreignPlatform(head); platform != "" {
			return ProgramArchError{Path: e.Path, Platform: platform}
		}
	}
	return nil
}

// headLen covers an ELF header's e_machine (offset 18) and a Mach-O's
// magic and its fat header's count.
const headLen = 20

// head is up to the first headLen bytes of a regular file.
func (t *Tree) head(e *Entry) ([]byte, error) {
	rc, err := t.Open(e)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b := make([]byte, headLen)
	n, err := io.ReadFull(rc, b)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	return b[:n], nil
}

// foreignPlatform is "" for a file that is not a program or is built for
// linux/arm64, else the platform its header names.
func foreignPlatform(b []byte) string {
	if len(b) >= 20 && string(b[:4]) == "\x7fELF" {
		var order binary.ByteOrder = binary.LittleEndian
		if b[5] == 2 {
			order = binary.BigEndian
		}
		m := elf.Machine(order.Uint16(b[18:20]))
		if m == elf.EM_AARCH64 {
			return ""
		}
		return elfPlatform(m)
	}
	if len(b) < 4 {
		return ""
	}
	switch string(b[:4]) {
	case "\xfe\xed\xfa\xcf", "\xcf\xfa\xed\xfe":
		return "macOS"
	case "\xca\xfe\xba\xbe", "\xbe\xba\xfe\xca":
		// A fat Mach-O and a Java class file start alike. A fat file's next
		// four bytes count its architectures, a few at most; a class file's
		// are its version, 45 or more in the second pair.
		if len(b) < 8 {
			return ""
		}
		var n uint32
		if b[0] == 0xca {
			n = binary.BigEndian.Uint32(b[4:8])
		} else {
			n = binary.LittleEndian.Uint32(b[4:8])
		}
		if n >= 1 && n <= 30 {
			return "macOS"
		}
	}
	return ""
}

// elfPlatform names an ELF machine the way a platform is written.
func elfPlatform(m elf.Machine) string {
	switch m {
	case elf.EM_X86_64:
		return "linux/amd64"
	case elf.EM_386:
		return "linux/386"
	case elf.EM_ARM:
		return "linux/arm"
	case elf.EM_PPC64:
		return "linux/ppc64"
	case elf.EM_S390:
		return "linux/s390x"
	case elf.EM_RISCV:
		return "linux/riscv64"
	}
	return "linux/" + strings.ToLower(strings.TrimPrefix(m.String(), "EM_"))
}
