package projection

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

const (
	seenColdMagic      = "AFSEEN02"
	seenColdRecordSize = 20 // [16]byte id + uint32 dayIdx
	seenColdHeaderSize = 8 + 4 + 4 + 257*4
	seenBloomBitsPerID = 10
)

// dayTable interns UTC YYYY-MM-DD day strings to 1-based uint32 indices so
// millions of events share a few hundred strings without wrapping.
type dayTable struct {
	days  []string // index 0 is ""
	byDay map[string]uint32
}

func newDayTable() *dayTable {
	return &dayTable{
		days:  []string{""},
		byDay: map[string]uint32{},
	}
}

func (d *dayTable) intern(day string) uint32 {
	if day == "" {
		return 0
	}
	if idx, ok := d.byDay[day]; ok {
		return idx
	}
	idx := uint32(len(d.days))
	d.days = append(d.days, day)
	d.byDay[day] = idx
	return idx
}

func (d *dayTable) name(idx uint32) string {
	if int(idx) >= len(d.days) {
		return ""
	}
	return d.days[idx]
}

// addDayIdx maintains a sorted deduplicated slice of uint32 day indices.
func addDayIdx(days []uint32, idx uint32) []uint32 {
	if idx == 0 {
		return days
	}
	i, found := slices.BinarySearch(days, idx)
	if found {
		return days
	}
	days = append(days, 0)
	copy(days[i+1:], days[i:])
	days[i] = idx
	return days
}

// parseHexID16 decodes a 32-character lowercase hexadecimal ID into 16 bytes
// without allocating. Any non-lowercase or different-length string returns false
// so uppercase and lowercase string IDs stay distinct.
func parseHexID16(s string) ([16]byte, bool) {
	var out [16]byte
	if len(s) != 32 {
		return out, false
	}
	for i := range 16 {
		hi, ok1 := lowerHexNibble(s[2*i])
		lo, ok2 := lowerHexNibble(s[2*i+1])
		if !ok1 || !ok2 {
			return out, false
		}
		out[i] = (hi << 4) | lo
	}
	return out, true
}

func lowerHexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	default:
		return 0, false
	}
}

type coldSeenRecord struct {
	ID  [16]byte
	Day uint32
}

// seenIndex maps each seen event ID to its canonical day index using a
// pointer-free hot map for 32-hex IDs, a small fallback map for non-hex IDs,
// and an optional disposable on-disk sorted index + Bloom filter for cold days.
type seenIndex struct {
	hotHex map[[16]byte]uint32
	other  map[string]uint32

	coldPath       string
	coldFile       *os.File
	coldCount      uint32
	coldDataOffset int64
	coldPrefix     [257]uint32
	coldBloom      []uint64
	coldBloomBits  uint64
}

func newSeenIndex() *seenIndex {
	return &seenIndex{
		hotHex: map[[16]byte]uint32{},
		other:  map[string]uint32{},
	}
}

func (s *seenIndex) close() error {
	if s.coldFile == nil {
		return nil
	}
	err := s.coldFile.Close()
	s.coldFile = nil
	return err
}

func (s *seenIndex) lookup(id string) uint32 {
	if id == "" {
		return 0
	}
	if id16, ok := parseHexID16(id); ok {
		if d := s.hotHex[id16]; d != 0 {
			return d
		}
		if s.coldCount > 0 && s.bloomMayContain(id16) {
			if d, err := s.lookupCold(id16); err == nil {
				return d
			}
		}
		return 0
	}
	return s.other[id]
}

// add records id -> dayIdx if absent and returns the canonical dayIdx,
// whether id was newly added, and any cold-index I/O error. On a cold-index
// read failure, id is left unclassified and hotHex is NOT modified.
func (s *seenIndex) add(id string, dayIdx uint32) (uint32, bool, error) {
	if id == "" {
		return 0, true, nil
	}
	if id16, ok := parseHexID16(id); ok {
		if d := s.hotHex[id16]; d != 0 {
			return d, false, nil
		}
		if s.coldCount > 0 && s.bloomMayContain(id16) {
			d, err := s.lookupCold(id16)
			if err != nil {
				return 0, false, err
			}
			if d != 0 {
				return d, false, nil
			}
		}
		s.hotHex[id16] = dayIdx
		return dayIdx, true, nil
	}
	if d := s.other[id]; d != 0 {
		return d, false, nil
	}
	s.other[id] = dayIdx
	return dayIdx, true, nil
}

func (s *seenIndex) bloomHashes(id [16]byte) (uint64, uint64, uint64) {
	h1 := binary.LittleEndian.Uint64(id[0:8])
	h2 := binary.LittleEndian.Uint64(id[8:16])
	h3 := h1*0x9e3779b97f4a7c15 ^ (h2 >> 17) ^ (h2 << 13)
	m := s.coldBloomBits
	return h1 % m, h2 % m, h3 % m
}

func (s *seenIndex) bloomAdd(id [16]byte) {
	b1, b2, b3 := s.bloomHashes(id)
	s.coldBloom[b1>>6] |= 1 << (b1 & 63)
	s.coldBloom[b2>>6] |= 1 << (b2 & 63)
	s.coldBloom[b3>>6] |= 1 << (b3 & 63)
}

func (s *seenIndex) bloomMayContain(id [16]byte) bool {
	if s.coldBloomBits == 0 {
		return false
	}
	b1, b2, b3 := s.bloomHashes(id)
	return (s.coldBloom[b1>>6]&(1<<(b1&63))) != 0 &&
		(s.coldBloom[b2>>6]&(1<<(b2&63))) != 0 &&
		(s.coldBloom[b3>>6]&(1<<(b3&63))) != 0
}

func (s *seenIndex) lookupCold(target [16]byte) (uint32, error) {
	if s.coldCount == 0 {
		return 0, nil
	}
	if s.coldFile == nil {
		return 0, errors.New("seen cold index: file closed")
	}
	lo := s.coldPrefix[target[0]]
	hi := s.coldPrefix[int(target[0])+1]
	if lo >= hi {
		return 0, nil
	}
	var recBuf [seenColdRecordSize]byte
	// Binary search until the remaining range fits inside one 4 KiB page read.
	const pageRecords = 200 // 200 * 20 = 4000 bytes
	for hi-lo > pageRecords {
		mid := lo + (hi-lo)/2
		off := s.coldDataOffset + int64(mid)*seenColdRecordSize
		if _, err := s.coldFile.ReadAt(recBuf[:], off); err != nil {
			return 0, err
		}
		cmp := bytes.Compare(recBuf[:16], target[:])
		if cmp == 0 {
			return binary.LittleEndian.Uint32(recBuf[16:20]), nil
		}
		if cmp < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	count := int(hi - lo)
	var window [pageRecords * seenColdRecordSize]byte
	slice := window[:count*seenColdRecordSize]
	if _, err := s.coldFile.ReadAt(slice, s.coldDataOffset+int64(lo)*seenColdRecordSize); err != nil {
		return 0, err
	}
	l, r := 0, count
	for l < r {
		m := l + (r-l)/2
		off := m * seenColdRecordSize
		cmp := bytes.Compare(slice[off:off+16], target[:])
		if cmp == 0 {
			return binary.LittleEndian.Uint32(slice[off+16 : off+20]), nil
		}
		if cmp < 0 {
			l = m + 1
		} else {
			r = m
		}
	}
	return 0, nil
}

// spillCold merges the existing cold index with every hex ID whose day index is
// not in keepDays into a sorted on-disk binary index at path, returns its
// SHA-256 digest computed inline while writing (avoiding save-side TOCTOU), and
// frees spilled IDs from hotHex. The existing cold file is streamed, not loaded.
// On any error or concurrent path replacement the index is left as it was, so
// lookups and exact-ID dedupe never lose or mismatch cold IDs.
func (s *seenIndex) spillCold(path string, keepDays map[uint32]bool) ([32]byte, error) {
	var zero [32]byte
	var fresh []coldSeenRecord
	hotNext := make(map[[16]byte]uint32, 1024)
	for id, day := range s.hotHex {
		if keepDays[day] {
			hotNext[id] = day
		} else {
			fresh = append(fresh, coldSeenRecord{ID: id, Day: day})
		}
	}
	count := s.coldCount + uint32(len(fresh))
	if count == 0 {
		_ = s.close()
		_ = os.Remove(path)
		s.coldBloom = nil
		s.coldBloomBits = 0
		s.coldPath = ""
		return zero, nil
	}
	slices.SortFunc(fresh, func(a, b coldSeenRecord) int {
		return bytes.Compare(a.ID[:], b.ID[:])
	})

	bloomBits := uint64(count) * seenBloomBitsPerID
	if bloomBits < 64 {
		bloomBits = 64
	}
	bloomWords := uint32((bloomBits + 63) / 64)
	bloomBits = uint64(bloomWords) * 64
	bloom := make([]uint64, bloomWords)

	tmpSeen := seenIndex{coldBloom: bloom, coldBloomBits: bloomBits}
	var prefix [257]uint32
	// The header precedes the records, so walk them once to build it.
	tally := func(r coldSeenRecord) error {
		prefix[int(r.ID[0])+1]++
		tmpSeen.bloomAdd(r.ID)
		return nil
	}
	for _, r := range fresh {
		_ = tally(r)
	}
	if err := s.eachCold(tally); err != nil {
		return zero, err
	}
	for i := 1; i < len(prefix); i++ {
		prefix[i] += prefix[i-1]
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return zero, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".seen-cold-*.tmp")
	if err != nil {
		return zero, err
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath) // already renamed away on success
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return zero, err
	}
	bw := bufio.NewWriterSize(tmp, 256<<10)
	h := sha256.New()
	mw := io.MultiWriter(bw, h)
	var hdr [seenColdHeaderSize]byte
	copy(hdr[0:8], seenColdMagic)
	binary.LittleEndian.PutUint32(hdr[8:12], count)
	binary.LittleEndian.PutUint32(hdr[12:16], bloomWords)
	for i := range 257 {
		binary.LittleEndian.PutUint32(hdr[16+i*4:20+i*4], prefix[i])
	}
	if _, err := mw.Write(hdr[:]); err != nil {
		return zero, err
	}
	var wordBuf [8]byte
	for _, w := range bloom {
		binary.LittleEndian.PutUint64(wordBuf[:], w)
		if _, err := mw.Write(wordBuf[:]); err != nil {
			return zero, err
		}
	}
	var recBuf [seenColdRecordSize]byte
	emit := func(r coldSeenRecord) error {
		copy(recBuf[0:16], r.ID[:])
		binary.LittleEndian.PutUint32(recBuf[16:20], r.Day)
		_, err := mw.Write(recBuf[:])
		return err
	}
	next := 0
	if err := s.eachCold(func(old coldSeenRecord) error {
		for ; next < len(fresh) && bytes.Compare(fresh[next].ID[:], old.ID[:]) < 0; next++ {
			if err := emit(fresh[next]); err != nil {
				return err
			}
		}
		return emit(old)
	}); err != nil {
		return zero, err
	}
	for _, r := range fresh[next:] {
		if err := emit(r); err != nil {
			return zero, err
		}
	}
	if err := bw.Flush(); err != nil {
		return zero, err
	}
	if err := tmp.Sync(); err != nil {
		return zero, err
	}
	tmpInfo, err := tmp.Stat()
	if err != nil {
		return zero, err
	}
	if err := tmp.Close(); err != nil {
		return zero, err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return zero, err
	}
	f, err := os.Open(path)
	if err != nil {
		return zero, err
	}
	openedInfo, err := f.Stat()
	if err != nil || !os.SameFile(tmpInfo, openedInfo) {
		_ = f.Close()
		if err != nil {
			return zero, err
		}
		return zero, errors.New("seen cold index replaced concurrently during spill")
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	_ = s.close()
	s.hotHex = hotNext
	s.coldPath = path
	s.coldFile = f
	s.coldCount = count
	s.coldDataOffset = int64(seenColdHeaderSize) + int64(bloomWords)*8
	s.coldPrefix = prefix
	s.coldBloom = bloom
	s.coldBloomBits = bloomBits
	return sum, nil
}

// eachCold streams the cold records in ID order.
func (s *seenIndex) eachCold(yield func(coldSeenRecord) error) error {
	if s.coldCount == 0 {
		return nil
	}
	if s.coldFile == nil {
		return errors.New("seen cold index: file closed")
	}
	r := bufio.NewReaderSize(io.NewSectionReader(s.coldFile, s.coldDataOffset, int64(s.coldCount)*seenColdRecordSize), 256<<10)
	var buf [seenColdRecordSize]byte
	for range s.coldCount {
		if _, err := io.ReadFull(r, buf[:]); err != nil {
			return err
		}
		rec := coldSeenRecord{Day: binary.LittleEndian.Uint32(buf[16:20])}
		copy(rec.ID[:], buf[:16])
		if err := yield(rec); err != nil {
			return err
		}
	}
	return nil
}

// loadCold opens path once, verifies its header, size, Bloom table, and exact
// SHA-256 digest over that single open handle (eliminating load-side TOCTOU),
// and retains the verified handle for ReadAt lookups.
func (s *seenIndex) loadCold(path string, wantCount uint32, wantSHA [32]byte) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	h := sha256.New()
	tr := io.TeeReader(f, h)
	var hdr [seenColdHeaderSize]byte
	if _, err := io.ReadFull(tr, hdr[:]); err != nil {
		_ = f.Close()
		return err
	}
	if string(hdr[0:8]) != seenColdMagic {
		_ = f.Close()
		return errors.New("seen cold index: bad magic")
	}
	count := binary.LittleEndian.Uint32(hdr[8:12])
	bloomWords := binary.LittleEndian.Uint32(hdr[12:16])
	if count != wantCount {
		_ = f.Close()
		return fmt.Errorf("seen cold index: count %d != expected %d", count, wantCount)
	}
	dataOffset := int64(seenColdHeaderSize) + int64(bloomWords)*8
	wantRecordsBytes := int64(count) * seenColdRecordSize
	wantSize := dataOffset + wantRecordsBytes
	if fi.Size() != wantSize {
		_ = f.Close()
		return fmt.Errorf("seen cold index: size %d != expected %d", fi.Size(), wantSize)
	}
	var prefix [257]uint32
	for i := range 257 {
		prefix[i] = binary.LittleEndian.Uint32(hdr[16+i*4 : 20+i*4])
		if i > 0 && prefix[i] < prefix[i-1] {
			_ = f.Close()
			return errors.New("seen cold index: non-monotonic prefix table")
		}
	}
	if prefix[256] != count {
		_ = f.Close()
		return errors.New("seen cold index: prefix total mismatch")
	}
	bloomRaw := make([]byte, int(bloomWords)*8)
	if _, err := io.ReadFull(tr, bloomRaw); err != nil {
		_ = f.Close()
		return err
	}
	copied, err := io.Copy(h, f)
	if err != nil {
		_ = f.Close()
		return err
	}
	if copied != wantRecordsBytes {
		_ = f.Close()
		return fmt.Errorf("seen cold index: record payload bytes %d != expected %d", copied, wantRecordsBytes)
	}
	if !bytes.Equal(h.Sum(nil), wantSHA[:]) {
		_ = f.Close()
		return errors.New("seen cold index: sha256 mismatch")
	}
	bloom := make([]uint64, bloomWords)
	for i := range bloom {
		bloom[i] = binary.LittleEndian.Uint64(bloomRaw[i*8 : i*8+8])
	}
	_ = s.close()
	s.coldPath = path
	s.coldFile = f
	s.coldCount = count
	s.coldDataOffset = dataOffset
	s.coldPrefix = prefix
	s.coldBloom = bloom
	s.coldBloomBits = uint64(bloomWords) * 64
	return nil
}

func (s *seenIndex) readAllCold() ([]coldSeenRecord, error) {
	if s.coldFile == nil || s.coldCount == 0 {
		return nil, nil
	}
	out := make([]coldSeenRecord, s.coldCount)
	buf := make([]byte, int(s.coldCount)*seenColdRecordSize)
	if _, err := s.coldFile.ReadAt(buf, s.coldDataOffset); err != nil {
		return nil, err
	}
	for i := range out {
		off := i * seenColdRecordSize
		copy(out[i].ID[:], buf[off:off+16])
		out[i].Day = binary.LittleEndian.Uint32(buf[off+16 : off+20])
	}
	return out, nil
}

// allAsMap materializes the full seen table for equivalence tests only.
func (s *seenIndex) allAsMap(days *dayTable) map[string]string {
	out := make(map[string]string, len(s.hotHex)+len(s.other)+int(s.coldCount))
	if cold, err := s.readAllCold(); err == nil {
		for _, r := range cold {
			out[hex.EncodeToString(r.ID[:])] = days.name(r.Day)
		}
	}
	for id, d := range s.hotHex {
		out[hex.EncodeToString(id[:])] = days.name(d)
	}
	for id, d := range s.other {
		out[id] = days.name(d)
	}
	return out
}
