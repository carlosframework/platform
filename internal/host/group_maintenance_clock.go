package host

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The edges object's generation is written by this box's own agent using the
// same clock. Both btime and the tick offset are truncated to whole seconds.
// started_at is a lower bound, up to two seconds early; compare with a generation
// at least two seconds later and check the edge identity has not changed.
func maintenanceProcessStartedAt(procRoot, start string) (string, error) {
	ticks, err := strconv.ParseUint(start, 10, 64)
	if err != nil || ticks == 0 {
		return "", errors.New("process start ticks unavailable")
	}
	stat, err := maintenanceReadProc(filepath.Join(procRoot, "stat"), 1<<20)
	if err != nil {
		return "", err
	}
	boot := uint64(0)
	for _, line := range strings.Split(string(stat), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "btime" {
			if len(fields) != 2 || boot != 0 {
				return "", errors.New("boot time invalid")
			}
			boot, err = strconv.ParseUint(fields[1], 10, 64)
			if err != nil || boot == 0 {
				return "", errors.New("boot time invalid")
			}
		}
	}
	if boot == 0 {
		return "", errors.New("boot time unavailable")
	}
	aux, err := maintenanceReadProc(filepath.Join(procRoot, "self", "auxv"), 65536)
	if err != nil {
		return "", err
	}
	word := strconv.IntSize / 8
	if len(aux)%(2*word) != 0 {
		return "", errors.New("auxv invalid")
	}
	read := func(b []byte) uint64 {
		if word == 4 {
			return uint64(binary.NativeEndian.Uint32(b))
		}
		return binary.NativeEndian.Uint64(b)
	}
	hz := uint64(0)
	ended := false
	for i := 0; i < len(aux); i += 2 * word {
		key, value := read(aux[i:]), read(aux[i+word:])
		if key == 0 {
			ended = true
			break
		}
		if key == 17 { // AT_CLKTCK, supplied by the kernel for this process.
			if hz != 0 || value == 0 || value > 1e9 {
				return "", errors.New("clock ticks invalid")
			}
			hz = value
		}
	}
	if !ended || hz == 0 {
		return "", errors.New("AT_CLKTCK unavailable")
	}
	const maxRFC3339Second = 253402300799
	seconds := ticks / hz
	if boot > maxRFC3339Second || seconds > maxRFC3339Second-boot {
		return "", errors.New("process start time out of range")
	}
	return time.Unix(int64(boot+seconds), 0).UTC().Format(time.RFC3339), nil
}

func maintenanceReadProc(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("process clock input too large")
	}
	return b, nil
}
