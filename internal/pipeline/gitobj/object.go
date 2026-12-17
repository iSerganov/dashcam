package gitobj

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"strconv"
)

// kind is an object's type, numbered as packfiles number it.
type kind int

const (
	kindCommit   kind = 1
	kindTree     kind = 2
	kindBlob     kind = 3
	kindTag      kind = 4
	kindOfsDelta kind = 6
	kindRefDelta kind = 7
)

var kindNames = map[string]kind{"commit": kindCommit, "tree": kindTree, "blob": kindBlob, "tag": kindTag}

// object returns the type and content of the object h, if its content is at most maxSize bytes.
func (r *Repo) object(ctx context.Context, h [hashLen]byte, maxSize int64) (kind, []byte, error) {
	return r.objectAt(ctx, h, maxSize, 0)
}

func (r *Repo) objectAt(ctx context.Context, h [hashLen]byte, maxSize int64, depth int) (kind, []byte, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	if depth > maxDepth {
		return 0, nil, ErrTooLarge
	}
	name := hex.EncodeToString(h[:])
	f, err := openIn(r.common, path.Join("objects", name[:2], name[2:]))
	if err == nil {
		defer func() { _ = f.Close() }()
		return readLoose(f, maxSize)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return 0, nil, err
	}
	if err := r.loadPacks(); err != nil {
		return 0, nil, err
	}
	for _, p := range r.packs {
		offset, found, err := p.find(h)
		if err != nil {
			return 0, nil, err
		}
		if found {
			return r.packed(ctx, p, offset, maxSize, depth)
		}
	}
	return 0, nil, fmt.Errorf("%w: object %s is missing", ErrCorrupt, name)
}

// readLoose reads a loose object: zlib data holding "<type> <size>\x00<content>".
func readLoose(f io.Reader, maxSize int64) (kind, []byte, error) {
	z, err := zlib.NewReader(f)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	br := bufio.NewReader(z)
	header, err := br.ReadString(0)
	if err != nil || len(header) > 32 {
		return 0, nil, ErrCorrupt
	}
	name, sizeText, found := bytes.Cut([]byte(header[:len(header)-1]), []byte(" "))
	k, known := kindNames[string(name)]
	size, err := strconv.ParseInt(string(sizeText), 10, 64)
	if !found || !known || err != nil || size < 0 {
		return 0, nil, ErrCorrupt
	}
	data, err := readN(br, size, maxSize)
	return k, data, err
}

// readN reads exactly size bytes, if size is at most maxSize.
func readN(r io.Reader, size, maxSize int64) ([]byte, error) {
	if size > maxSize {
		return nil, ErrTooLarge
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	return data, nil
}

// pack is a packfile and its version 2 index, read in place.
type pack struct {
	idx, data *os.File
	count     uint32
	fanout    [256]uint32
}

const (
	idxHeader  = 8
	fanoutSize = 256 * 4
)

var idxMagic = []byte{0xff, 't', 'O', 'c', 0, 0, 0, 2}

func (r *Repo) loadPacks() error {
	if r.packs != nil {
		return nil
	}
	r.packs = []*pack{}
	names, err := fs.Glob(r.common.FS(), "objects/pack/pack-*.idx")
	if err != nil {
		return err
	}
	for _, name := range names {
		p, err := r.openPack(name)
		if err != nil {
			return err
		}
		r.packs = append(r.packs, p)
	}
	return nil
}

func (r *Repo) openPack(idxName string) (*pack, error) {
	idx, err := openIn(r.common, idxName)
	if err != nil {
		return nil, err
	}
	data, err := openIn(r.common, idxName[:len(idxName)-len(".idx")]+".pack")
	if err != nil {
		return nil, errors.Join(err, idx.Close())
	}
	p := &pack{idx: idx, data: data}
	header := make([]byte, idxHeader+fanoutSize)
	if _, err := idx.ReadAt(header, 0); err != nil || !bytes.Equal(header[:idxHeader], idxMagic) {
		return nil, errors.Join(ErrCorrupt, p.close())
	}
	for i := range p.fanout {
		p.fanout[i] = binary.BigEndian.Uint32(header[idxHeader+4*i:])
	}
	p.count = p.fanout[255]
	return p, nil
}

func (p *pack) close() error {
	return errors.Join(p.idx.Close(), p.data.Close())
}

// find returns the offset of h in the packfile, by a binary search of the index's sorted names.
func (p *pack) find(h [hashLen]byte) (int64, bool, error) {
	lo := uint32(0)
	if h[0] > 0 {
		lo = p.fanout[h[0]-1]
	}
	hi := p.fanout[h[0]]
	if lo > hi || hi > p.count {
		return 0, false, ErrCorrupt
	}
	names := int64(idxHeader + fanoutSize)
	var name [hashLen]byte
	for lo < hi {
		mid := lo + (hi-lo)/2
		if _, err := p.idx.ReadAt(name[:], names+int64(mid)*hashLen); err != nil {
			return 0, false, ErrCorrupt
		}
		switch bytes.Compare(name[:], h[:]) {
		case 0:
			offset, err := p.offset(mid)
			return offset, err == nil, err
		case -1:
			lo = mid + 1
		default:
			hi = mid
		}
	}
	return 0, false, nil
}

// offset reads the packfile offset of the i-th object: 31 bits, or with the top bit set, the
// index of a 64-bit offset in the table after the small ones.
func (p *pack) offset(i uint32) (int64, error) {
	small := int64(idxHeader+fanoutSize) + int64(p.count)*(hashLen+4)
	var b [8]byte
	if _, err := p.idx.ReadAt(b[:4], small+int64(i)*4); err != nil {
		return 0, ErrCorrupt
	}
	v := binary.BigEndian.Uint32(b[:4])
	if v&0x80000000 == 0 {
		return int64(v), nil
	}
	large := small + int64(p.count)*4 + int64(v&0x7fffffff)*8
	if _, err := p.idx.ReadAt(b[:], large); err != nil {
		return 0, ErrCorrupt
	}
	offset := binary.BigEndian.Uint64(b[:])
	if offset > 1<<62 {
		return 0, ErrCorrupt
	}
	return int64(offset), nil
}

// packed reads the object at offset, applying its deltas. A delta's base is read before the
// delta is inflated, so a chain of deltas holds one inflated delta at a time, not one a link.
func (r *Repo) packed(ctx context.Context, p *pack, offset, maxSize int64, depth int) (kind, []byte, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	if depth > maxDepth {
		return 0, nil, ErrTooLarge
	}
	br := bufio.NewReader(io.NewSectionReader(p.data, offset, 1<<62))
	k, size, err := objectHeader(br)
	if err != nil {
		return 0, nil, err
	}
	switch k {
	case kindCommit, kindTree, kindBlob, kindTag:
		data, err := inflate(br, size, maxSize)
		return k, data, err
	case kindOfsDelta, kindRefDelta:
		base, err := r.deltaBase(ctx, p, br, k, offset, maxSize, depth)
		if err != nil {
			return 0, nil, err
		}
		baseKind, baseData, err := base()
		if err != nil {
			return 0, nil, err
		}
		delta, err := inflate(br, size, maxSize)
		if err != nil {
			return 0, nil, err
		}
		out, err := applyDelta(baseData, delta, maxSize)
		return baseKind, out, err
	}
	return 0, nil, ErrCorrupt
}

// inflate reads the zlib stream at br, which holds size bytes.
func inflate(br io.Reader, size, maxSize int64) ([]byte, error) {
	z, err := zlib.NewReader(br)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	return readN(z, size, maxSize)
}

// deltaBase reads where the base of a delta at offset is, an offset back in the pack for an ofs
// delta and a hash for a ref delta, and returns a func that reads that base.
func (r *Repo) deltaBase(
	ctx context.Context, p *pack, br *bufio.Reader, k kind, offset, maxSize int64, depth int,
) (func() (kind, []byte, error), error) {
	if k == kindOfsDelta {
		back, err := ofsDeltaOffset(br)
		if err != nil || back > offset {
			return nil, ErrCorrupt
		}
		return func() (kind, []byte, error) { return r.packed(ctx, p, offset-back, maxSize, depth+1) }, nil
	}
	var h [hashLen]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		return nil, ErrCorrupt
	}
	return func() (kind, []byte, error) { return r.objectAt(ctx, h, maxSize, depth+1) }, nil
}

// objectHeader reads a packed object's type and size: three bits of type and four of size in the
// first byte, then seven bits of size a byte while the top bit is set.
func objectHeader(br io.ByteReader) (kind, int64, error) {
	b, err := br.ReadByte()
	if err != nil {
		return 0, 0, ErrCorrupt
	}
	k := kind(b >> 4 & 7)
	size := int64(b & 0x0f)
	for shift := 4; b&0x80 != 0; shift += 7 {
		if shift > 56 {
			return 0, 0, ErrCorrupt
		}
		if b, err = br.ReadByte(); err != nil {
			return 0, 0, ErrCorrupt
		}
		size |= int64(b&0x7f) << shift
	}
	return k, size, nil
}

// ofsDeltaOffset reads how far back an ofs-delta's base starts: seven bits a byte, adding one
// before each shift, so each length has its own range.
func ofsDeltaOffset(br io.ByteReader) (int64, error) {
	b, err := br.ReadByte()
	if err != nil {
		return 0, ErrCorrupt
	}
	back := int64(b & 0x7f)
	for i := 0; b&0x80 != 0; i++ {
		if i > 8 {
			return 0, ErrCorrupt
		}
		if b, err = br.ReadByte(); err != nil {
			return 0, ErrCorrupt
		}
		back = (back+1)<<7 | int64(b&0x7f)
	}
	return back, nil
}

// applyDelta builds an object from base and a delta: the two sizes, then instructions that copy a
// range of base or insert the bytes that follow.
func applyDelta(base, delta []byte, maxSize int64) ([]byte, error) {
	d := bytes.NewReader(delta)
	size, err := deltaSize(d, uint64(len(base)), maxSize)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, size)
	for d.Len() > 0 {
		op, _ := d.ReadByte()
		if op&0x80 == 0 {
			if op == 0 || int(op) > d.Len() {
				return nil, ErrCorrupt
			}
			out = append(out, delta[len(delta)-d.Len():][:op]...)
			_, _ = d.Seek(int64(op), io.SeekCurrent)
			continue
		}
		start, n, err := copyRange(d, op)
		if err != nil || start+n > uint64(len(base)) {
			return nil, ErrCorrupt
		}
		out = append(out, base[start:start+n]...)
	}
	if uint64(len(out)) != size {
		return nil, ErrCorrupt
	}
	return out, nil
}

// deltaSize reads a delta's two sizes, checks the first is baseLen, and returns the second, the
// size of the object it builds.
func deltaSize(d io.ByteReader, baseLen uint64, maxSize int64) (uint64, error) {
	baseSize, err1 := binary.ReadUvarint(d)
	size, err2 := binary.ReadUvarint(d)
	if err1 != nil || err2 != nil || baseSize != baseLen {
		return 0, ErrCorrupt
	}
	if size > math.MaxInt64 || int64(size) > maxSize {
		return 0, ErrTooLarge
	}
	return size, nil
}

// copyRange reads a copy instruction's offset and length: op's low four bits say which offset
// bytes follow, the next three which length bytes. A length of 0 means 0x10000.
func copyRange(d io.ByteReader, op byte) (start, n uint64, err error) {
	for i := range 7 {
		if op&(1<<i) == 0 {
			continue
		}
		b, err := d.ReadByte()
		if err != nil {
			return 0, 0, ErrCorrupt
		}
		if i < 4 {
			start |= uint64(b) << (8 * i)
		} else {
			n |= uint64(b) << (8 * (i - 4))
		}
	}
	if n == 0 {
		n = 0x10000
	}
	return start, n, nil
}
