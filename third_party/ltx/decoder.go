package ltx

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc64"
	"io"

	"github.com/pierrec/lz4/v4"
)

// Decoder represents a decoder of an LTX file.
type Decoder struct {
	r  *inputReader // main reader
	zr *lz4.Reader  // lz4 reader

	header    Header
	trailer   Trailer
	pageIndex map[uint32]PageIndexElem
	state     string

	chksum Checksum
	hash   hash.Hash64
	pageN  int   // pages read
	n      int64 // bytes read
}

// NewDecoder returns a new instance of Decoder.
func NewDecoder(r io.Reader) *Decoder {
	in := &inputReader{r: r}
	return &Decoder{
		r:     in,
		zr:    lz4.NewReader(in),
		state: stateHeader,
		hash:  crc64.New(crc64.MakeTable(crc64.ISO)),
	}
}

// N returns the number of bytes read.
func (dec *Decoder) N() int64 { return dec.n }

// PageN returns the number of pages read.
func (dec *Decoder) PageN() int { return dec.pageN }

// Header returns a copy of the header.
func (dec *Decoder) Header() Header { return dec.header }

// Trailer returns a copy of the trailer. File checksum available after Close().
func (dec *Decoder) Trailer() Trailer { return dec.trailer }

// PostApplyPos returns the replication position after underlying the LTX file is applied.
// Only valid after successful Close().
func (dec *Decoder) PostApplyPos() Pos {
	return Pos{
		TXID:              dec.header.MaxTXID,
		PostApplyChecksum: dec.trailer.PostApplyChecksum,
	}
}

// PageIndex returns a mapping of page numbers to byte offsets and sizes of those pages.
// This returns the raw reference and not a copy.
func (dec *Decoder) PageIndex() map[uint32]PageIndexElem {
	return dec.pageIndex
}

// Close verifies the reader is at the end of the file and that the checksum matches.
func (dec *Decoder) Close() error {
	if dec.state == stateClosed {
		return nil // no-op
	} else if dec.state != stateClose {
		return fmt.Errorf("cannot close, expected %s", dec.state)
	}

	// Slurp the remaining data in to memory so we can use the ByteReader interface.
	// CARLOS patch (sqlite-integrity-safe): the end of the input is expected
	// here, so the raw reader is read; fewer bytes than a checksum is a file
	// cut short, not a panic, and the rest is read through inputReader. An
	// error the input returned with earlier bytes comes first.
	if dec.r.err != nil {
		return fmt.Errorf("read all: %w", dec.r.early())
	}
	remainingBytes, err := io.ReadAll(dec.r.r)
	if err != nil {
		return fmt.Errorf("read all: %w", err)
	} else if len(remainingBytes) < ChecksumSize {
		return fmt.Errorf("read trailer: %w", io.ErrUnexpectedEOF)
	}
	remaining := &inputReader{r: bytes.NewReader(remainingBytes)}

	// Write everything but the file checksum to the hash.
	dec.writeToHash(remainingBytes[:len(remainingBytes)-ChecksumSize])

	// Read page index.
	if dec.pageIndex, err = DecodePageIndex(remaining, 0, dec.header.MinTXID, dec.header.MaxTXID); err != nil {
		return fmt.Errorf("read page index: %w", err)
	}

	// Read trailer.
	b := make([]byte, TrailerSize)
	if _, err := io.ReadFull(remaining, b); err != nil {
		return fmt.Errorf("read trailer: %w", err)
	} else if err := dec.trailer.UnmarshalBinary(b); err != nil {
		return fmt.Errorf("unmarshal trailer: %w", err)
	}

	// TODO: Ensure last read page is equal to the commit for snapshot LTX files

	// Compare file checksum with checksum in trailer.
	if chksum := ChecksumFlag | Checksum(dec.hash.Sum64()); chksum != dec.trailer.FileChecksum {
		return ErrChecksumMismatch
	}

	// Verify post-apply checksum for snapshot files if checksums are being tracked.
	if dec.header.IsSnapshot() && !dec.header.NoChecksum() {
		if dec.trailer.PostApplyChecksum != dec.chksum {
			return fmt.Errorf("post-apply checksum in trailer (%s) does not match calculated checksum (%s)", dec.trailer.PostApplyChecksum, dec.chksum)
		}
	}

	// Update state to mark as closed.
	dec.state = stateClosed

	return nil
}

// DecodeHeader reads the LTX file header frame and stores it internally.
// Call Header() to retrieve the header after this is successfully called.
func (dec *Decoder) DecodeHeader() error {
	b := make([]byte, HeaderSize)
	if err := dec.r.readFull(b); err != nil {
		return err
	} else if err := dec.header.UnmarshalBinary(b); err != nil {
		return fmt.Errorf("unmarshal header: %w", err)
	}

	dec.writeToHash(b)
	dec.state = statePage

	if err := dec.header.Validate(); err != nil {
		return err
	}

	// Initialize checksum if checksum tracking is enabled.
	if !dec.header.NoChecksum() {
		dec.chksum = ChecksumFlag
	}

	return nil
}

// DecodePage reads the next page header into hdr and associated page data.
func (dec *Decoder) DecodePage(hdr *PageHeader, data []byte) error {
	if dec.state == stateClosed {
		return ErrDecoderClosed
	} else if dec.state == stateClose {
		return io.EOF
	} else if dec.state != statePage {
		return fmt.Errorf("cannot read page header, expected %s", dec.state)
	} else if uint32(len(data)) != dec.header.PageSize {
		return fmt.Errorf("invalid page buffer size: %d, expecting %d", len(data), dec.header.PageSize)
	}

	// Read and unmarshal page header.
	b := make([]byte, PageHeaderSize)
	if err := dec.r.readFull(b); err != nil {
		return err
	} else if err := hdr.UnmarshalBinary(b); err != nil {
		return fmt.Errorf("unmarshal: %w", err)
	}

	dec.writeToHash(b)

	// An empty page header indicates the end of the page block.
	if hdr.IsZero() {
		dec.state = stateClose
		return io.EOF
	}

	if err := hdr.Validate(); err != nil {
		return err
	}

	// Read page data next.
	dec.zr.Reset(dec.r)
	if _, err := io.ReadFull(dec.zr, data); err == io.EOF {
		// CARLOS patch (sqlite-integrity-safe): the input never says io.EOF,
		// so this is an lz4 frame that held no data. Only the zero page
		// header may end the page block.
		return dec.r.heldWith(io.ErrUnexpectedEOF)
	} else if err != nil {
		// CARLOS patch (#1685): a malformed frame (a bad checksum, too few
		// bytes) whose last bytes came with a read error keeps that cause.
		return dec.r.heldWith(err)
	}
	dec.writeToHash(data)
	dec.pageN++

	// Read off the LZ4 trailer frame to ensure we hit EOF.
	if err := dec.readLZ4Trailer(); err != nil {
		return fmt.Errorf("read lz4 trailer: %w", err)
	}

	// Calculate checksum while decoding snapshots if tracking checksums.
	if dec.header.IsSnapshot() && !dec.header.NoChecksum() {
		if hdr.Pgno != LockPgno(dec.header.PageSize) {
			dec.chksum = ChecksumFlag | (dec.chksum ^ ChecksumPage(hdr.Pgno, data))
		}
	}

	return nil
}

// Verify reads the entire file. Header & trailer can be accessed via methods
// after the file is successfully verified. All other data is discarded.
func (dec *Decoder) Verify() error {
	if err := dec.DecodeHeader(); err != nil {
		return fmt.Errorf("decode header: %w", err)
	}

	var pageHeader PageHeader
	data := make([]byte, dec.header.PageSize)
	for i := 0; ; i++ {
		if err := dec.DecodePage(&pageHeader, data); err == io.EOF {
			break
		} else if err != nil {
			return fmt.Errorf("decode page %d: %w", i, err)
		}
	}

	if err := dec.Close(); err != nil {
		return fmt.Errorf("close reader: %w", err)
	}
	return nil
}

// DecodeDatabaseTo decodes the LTX file as a SQLite database to w.
// The LTX file MUST be a snapshot file.
func (dec *Decoder) DecodeDatabaseTo(w io.Writer) error {
	if err := dec.DecodeHeader(); err != nil {
		return fmt.Errorf("decode header: %w", err)
	}

	hdr := dec.Header()
	lockPgno := hdr.LockPgno()
	if !dec.header.IsSnapshot() {
		return fmt.Errorf("cannot decode non-snapshot LTX file to SQLite database")
	}

	var pageHeader PageHeader
	data := make([]byte, dec.header.PageSize)
	for pgno := uint32(1); pgno <= hdr.Commit; pgno++ {
		if pgno == lockPgno {
			// Write empty page for lock page.
			for i := range data {
				data[i] = 0
			}
		} else {
			// Otherwise read the page from the LTX decoder.
			if err := dec.DecodePage(&pageHeader, data); err != nil {
				return fmt.Errorf("decode page %d: %w", pgno, err)
			} else if pageHeader.Pgno != pgno {
				return fmt.Errorf("unexpected pgno while decoding page: read %d, expected %d", pageHeader.Pgno, pgno)
			}
		}

		if _, err := w.Write(data); err != nil {
			return fmt.Errorf("write page %d: %w", pgno, err)
		}
	}

	// Issue one more final read and expect to see an EOF. This is required so
	// that the decoder can successfully close and validate.
	if err := dec.DecodePage(&pageHeader, data); err == nil {
		return fmt.Errorf("unexpected page %d after commit %d", pageHeader.Pgno, hdr.Commit)
	} else if err != io.EOF {
		return fmt.Errorf("unexpected error decoding after end of database: %w", err)
	}

	if err := dec.Close(); err != nil {
		return fmt.Errorf("close decoder: %w", err)
	}
	return nil
}

func (dec *Decoder) writeToHash(b []byte) {
	_, _ = dec.hash.Write(b)
	dec.n += int64(len(b))
}

// readLZ4Trailer reads the LZ4 trailer frame to ensure we hit EOF.
func (dec *Decoder) readLZ4Trailer() error {
	if _, err := io.ReadFull(dec.zr, make([]byte, 1)); err == nil {
		return dec.r.heldWith(fmt.Errorf("expected lz4 end frame"))
	} else if err != io.EOF {
		// CARLOS patch (sqlite-integrity-safe): keep the read's own error,
		// and (#1685) one the input gave with the frame's last bytes.
		return dec.r.heldWith(fmt.Errorf("expected lz4 end frame: %w", err))
	}
	// CARLOS patch (#1685): the frame is complete, so a page is a field
	// like any other, and an error the input gave with its last bytes (the
	// end mark or the content checksum) is reported here, as readFull
	// reports one with a field's last bytes. Otherwise a caller that stops
	// at this page (lastPageMatch) takes it as good over a failed read.
	return dec.r.held()
}

// inputReader is the Decoder's input. CARLOS patch (sqlite-integrity-safe):
// an LTX file ends only after its trailer, which Close reads, so any io.EOF
// from the input before that is a file cut short and reads as
// io.ErrUnexpectedEOF. Classifying it here, where every read of the file
// passes (header, page headers, lz4 page data, page index and its size,
// trailer), means DecodePage can return io.EOF only for the zero page header
// that ends the page block, and a cut file never passes for a complete one.
// Every other error is returned unchanged. An error that comes with bytes is
// held and returned from then on: io.ReadFull drops an error that arrives
// with the bytes that fill its buffer, and the next read could only say EOF.
// readFull is where a decode call reads a field, and readLZ4Trailer where a
// page's lz4 frame ends; both report a held error once the field is
// complete (held), so no call that stops after a field (DecodeHeader alone,
// DecodePage at the zero page header or after a page) succeeds over a read
// that failed.
type inputReader struct {
	r   io.Reader
	err error // the input's own error, held since the read that returned it
}

func (in *inputReader) Read(p []byte) (int, error) {
	if in.err != nil {
		return 0, in.early()
	}
	n, err := in.r.Read(p)
	if err != nil {
		in.err = err
		if n > 0 {
			return n, nil
		}
		return 0, in.early()
	}
	return n, nil
}

// early is the held error as a read reports it: the input's end before the
// trailer is a file cut short.
func (in *inputReader) early() error {
	if in.err == io.EOF { // io.EOF's contract: returned as itself, never wrapped
		return io.ErrUnexpectedEOF
	}
	return in.err
}

// readFull fills b, then returns an error the input gave with b's last bytes.
func (in *inputReader) readFull(b []byte) error {
	if _, err := io.ReadFull(in, b); err != nil {
		return err
	}
	return in.held()
}

// held is the check for a field just completed: the error the input gave
// with the field's last bytes, if any. The input's end (io.EOF) is no error
// for a complete field: a ranged read of just the header, or of one page,
// ends there. readFull and readLZ4Trailer (a page's lz4 frame) share it
// (#1685).
func (in *inputReader) held() error {
	if in.err != nil && in.err != io.EOF {
		return in.err
	}
	return nil
}

// heldWith is err, joined with the held error when the input gave one with
// the bytes that err was decoded from (#1685): a frame the lz4 reader
// rejects (bad checksum, short, malformed) after a connection reset still
// says reset, so errors.Is finds the transport cause as well as the format
// one.
func (in *inputReader) heldWith(err error) error {
	h := in.held()
	if h == nil || errors.Is(err, h) {
		return err
	}
	return fmt.Errorf("%w: %w", h, err)
}

// ReadByte serves DecodePageIndex, which reads uvarints.
func (in *inputReader) ReadByte() (byte, error) {
	var b [1]byte
	if _, err := io.ReadFull(in, b[:]); err != nil {
		return 0, err
	}
	return b[0], nil
}

// DecodeHeader decodes the header from r. Returns the header & read bytes.
func DecodeHeader(r io.Reader) (hdr Header, data []byte, err error) {
	data = make([]byte, HeaderSize)
	n, err := io.ReadFull(r, data)
	if err != nil {
		return hdr, data[:n], err
	} else if err := hdr.UnmarshalBinary(data); err != nil {
		return hdr, data[:n], err
	}
	return hdr, data, nil
}

// DecodePageData decodes the page header & data from a single frame.
func DecodePageData(b []byte) (hdr PageHeader, data []byte, err error) {
	if err := hdr.UnmarshalBinary(b); err != nil {
		return hdr, data, fmt.Errorf("unmarshal: %w", err)
	}
	if hdr.IsZero() {
		return hdr, data, nil
	}

	zr := lz4.NewReader(bytes.NewReader(b[PageHeaderSize:]))
	data, err = io.ReadAll(zr)
	return hdr, data, err
}

// DecodePageIndex decodes the page index from r.
func DecodePageIndex(r io.ByteReader, level int, minTXID, maxTXID TXID) (map[uint32]PageIndexElem, error) {
	pageIndex := make(map[uint32]PageIndexElem)

	for {
		pgno, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, fmt.Errorf("read page index pgno: %w", err)
		} else if pgno == 0 {
			break // End when we hit the end marker.
		}

		offset, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, fmt.Errorf("read page index offset: %w", err)
		}
		size, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, fmt.Errorf("read page index size: %w", err)
		}

		pageIndex[uint32(pgno)] = PageIndexElem{
			Level:   level,
			MinTXID: minTXID,
			MaxTXID: maxTXID,
			Offset:  int64(offset),
			Size:    int64(size),
		}
	}

	// Read size of page index.
	var size uint64
	if err := binary.Read(r.(io.Reader), binary.BigEndian, &size); err != nil {
		return nil, fmt.Errorf("read page index size: %w", err)
	}

	return pageIndex, nil
}
