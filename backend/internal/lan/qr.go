package lan

import (
	"errors"
	"strings"
)

// ErrQRTooLong is returned when the text does not fit the supported QR sizes.
var ErrQRTooLong = errors.New("lan: text too long for a terminal QR code")

// QR code encoder for short text such as a LAN URL: byte mode, error
// correction level L, versions 1 to 6 (up to 134 bytes). Versions 7 and up need
// version-information blocks and are not needed for a URL, so they are left out.
// The construction follows ISO/IEC 18004; tests compare output module by module
// with an independent encoder.

type qrVersion struct {
	total     int // raw codewords
	eccPerBlk int
	blocks    int
}

var qrVersions = [...]qrVersion{
	1: {26, 7, 1},
	2: {44, 10, 1},
	3: {70, 15, 1},
	4: {100, 20, 1},
	5: {134, 26, 1},
	6: {172, 18, 2},
}

const maxQRVersion = 6

// QR is a square matrix of modules; true is dark.
type QR struct {
	Size    int
	Modules [][]bool
	Version int
	Mask    int
}

// EncodeQR encodes text, choosing the smallest version and the mask with the
// lowest penalty score.
func EncodeQR(text string) (QR, error) {
	return encodeQR(text, -1)
}

func encodeQR(text string, forcedMask int) (QR, error) {
	data := []byte(text)
	version := 0
	for v := 1; v <= maxQRVersion; v++ {
		info := qrVersions[v]
		capacityBits := (info.total - info.eccPerBlk*info.blocks) * 8
		if 4+8+len(data)*8 <= capacityBits {
			version = v
			break
		}
	}
	if version == 0 {
		return QR{}, ErrQRTooLong
	}
	codewords := qrAddECC(qrDataCodewords(data, version), version)

	q := newQRBuilder(version)
	q.drawFunctionPatterns()
	q.drawCodewords(codewords)

	mask := forcedMask
	if mask < 0 {
		best := -1
		for m := 0; m < 8; m++ {
			q.applyMask(m)
			q.drawFormatBits(m)
			if penalty := q.penalty(); best < 0 || penalty < best {
				best, mask = penalty, m
			}
			q.applyMask(m) // masking twice undoes it
		}
	}
	q.applyMask(mask)
	q.drawFormatBits(mask)
	return QR{Size: q.size, Modules: q.modules, Version: version, Mask: mask}, nil
}

func qrDataCodewords(data []byte, version int) []byte {
	info := qrVersions[version]
	capacity := info.total - info.eccPerBlk*info.blocks
	var bits []bool
	push := func(value, length int) {
		for i := length - 1; i >= 0; i-- {
			bits = append(bits, (value>>i)&1 == 1)
		}
	}
	push(0b0100, 4) // byte mode
	push(len(data), 8)
	for _, b := range data {
		push(int(b), 8)
	}
	capacityBits := capacity * 8
	terminator := min(4, capacityBits-len(bits))
	push(0, terminator)
	if rem := len(bits) % 8; rem != 0 {
		push(0, 8-rem)
	}
	out := make([]byte, 0, capacity)
	for i := 0; i < len(bits); i += 8 {
		var b byte
		for j := 0; j < 8; j++ {
			if bits[i+j] {
				b |= 1 << (7 - j)
			}
		}
		out = append(out, b)
	}
	for pad := byte(0xEC); len(out) < capacity; pad ^= 0xEC ^ 0x11 {
		out = append(out, pad)
	}
	return out
}

func qrAddECC(data []byte, version int) []byte {
	info := qrVersions[version]
	numShort := info.blocks - info.total%info.blocks
	shortLen := info.total / info.blocks
	divisor := rsDivisor(info.eccPerBlk)
	blocks := make([][]byte, 0, info.blocks)
	k := 0
	for i := 0; i < info.blocks; i++ {
		datLen := shortLen - info.eccPerBlk
		if i >= numShort {
			datLen++
		}
		dat := append([]byte(nil), data[k:k+datLen]...)
		k += datLen
		ecc := rsRemainder(dat, divisor)
		if i < numShort {
			dat = append(dat, 0)
		}
		blocks = append(blocks, append(dat, ecc...))
	}
	out := make([]byte, 0, info.total)
	for i := range blocks[0] {
		for j, block := range blocks {
			if i != shortLen-info.eccPerBlk || j >= numShort {
				out = append(out, block[i])
			}
		}
	}
	return out
}

func gfMul(x, y byte) byte {
	var z int
	for i := 7; i >= 0; i-- {
		z = (z << 1) ^ ((z >> 7) * 0x11D)
		z ^= int((y>>i)&1) * int(x)
	}
	return byte(z)
}

func rsDivisor(degree int) []byte {
	result := make([]byte, degree)
	result[degree-1] = 1
	root := byte(1)
	for i := 0; i < degree; i++ {
		for j := range result {
			result[j] = gfMul(result[j], root)
			if j+1 < len(result) {
				result[j] ^= result[j+1]
			}
		}
		root = gfMul(root, 0x02)
	}
	return result
}

func rsRemainder(data, divisor []byte) []byte {
	result := make([]byte, len(divisor))
	for _, b := range data {
		factor := b ^ result[0]
		copy(result, result[1:])
		result[len(result)-1] = 0
		for i, d := range divisor {
			result[i] ^= gfMul(d, factor)
		}
	}
	return result
}

type qrBuilder struct {
	version    int
	size       int
	modules    [][]bool
	isFunction [][]bool
}

func newQRBuilder(version int) *qrBuilder {
	size := 17 + 4*version
	q := &qrBuilder{version: version, size: size}
	q.modules = make([][]bool, size)
	q.isFunction = make([][]bool, size)
	for i := range q.modules {
		q.modules[i] = make([]bool, size)
		q.isFunction[i] = make([]bool, size)
	}
	return q
}

// set marks a function module at column x, row y.
func (q *qrBuilder) set(x, y int, dark bool) {
	q.modules[y][x] = dark
	q.isFunction[y][x] = true
}

func (q *qrBuilder) drawFunctionPatterns() {
	for i := 0; i < q.size; i++ {
		q.set(6, i, i%2 == 0)
		q.set(i, 6, i%2 == 0)
	}
	q.drawFinder(3, 3)
	q.drawFinder(q.size-4, 3)
	q.drawFinder(3, q.size-4)
	if q.version >= 2 {
		// Versions 2-6 have one alignment pattern; the others would overlap finders.
		last := q.size - 7
		for dy := -2; dy <= 2; dy++ {
			for dx := -2; dx <= 2; dx++ {
				q.set(last+dx, last+dy, max(abs(dx), abs(dy)) != 1)
			}
		}
	}
	q.drawFormatBits(0) // reserve the area; redrawn after masking
}

func (q *qrBuilder) drawFinder(x, y int) {
	for dy := -4; dy <= 4; dy++ {
		for dx := -4; dx <= 4; dx++ {
			xx, yy := x+dx, y+dy
			if xx < 0 || xx >= q.size || yy < 0 || yy >= q.size {
				continue
			}
			dist := max(abs(dx), abs(dy))
			q.set(xx, yy, dist != 2 && dist != 4)
		}
	}
}

func (q *qrBuilder) drawFormatBits(mask int) {
	const eclLow = 1 // format bits for error correction level L
	data := eclLow<<3 | mask
	rem := data
	for i := 0; i < 10; i++ {
		rem = (rem << 1) ^ ((rem >> 9) * 0x537)
	}
	bits := (data<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return (bits>>i)&1 == 1 }

	for i := 0; i <= 5; i++ {
		q.set(8, i, bit(i))
	}
	q.set(8, 7, bit(6))
	q.set(8, 8, bit(7))
	q.set(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		q.set(14-i, 8, bit(i))
	}
	for i := 0; i < 8; i++ {
		q.set(q.size-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		q.set(8, q.size-15+i, bit(i))
	}
	q.set(8, q.size-8, true) // dark module
}

func (q *qrBuilder) drawCodewords(data []byte) {
	i := 0
	for right := q.size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < q.size; vert++ {
			for j := 0; j < 2; j++ {
				x := right - j
				upward := (right+1)&2 == 0
				y := vert
				if upward {
					y = q.size - 1 - vert
				}
				if !q.isFunction[y][x] && i < len(data)*8 {
					q.modules[y][x] = (data[i>>3]>>(7-(i&7)))&1 == 1
					i++
				}
			}
		}
	}
}

func (q *qrBuilder) applyMask(mask int) {
	for y := 0; y < q.size; y++ {
		for x := 0; x < q.size; x++ {
			var invert bool
			switch mask {
			case 0:
				invert = (x+y)%2 == 0
			case 1:
				invert = y%2 == 0
			case 2:
				invert = x%3 == 0
			case 3:
				invert = (x+y)%3 == 0
			case 4:
				invert = (x/3+y/2)%2 == 0
			case 5:
				invert = x*y%2+x*y%3 == 0
			case 6:
				invert = (x*y%2+x*y%3)%2 == 0
			case 7:
				invert = ((x+y)%2+x*y%3)%2 == 0
			}
			if invert && !q.isFunction[y][x] {
				q.modules[y][x] = !q.modules[y][x]
			}
		}
	}
}

// penalty scores a masked symbol (ISO/IEC 18004 section 7.8.3); lower is better.
func (q *qrBuilder) penalty() int {
	score := 0
	line := func(get func(i int) bool) {
		run := 1
		for i := 1; i <= q.size; i++ {
			if i < q.size && get(i) == get(i-1) {
				run++
				continue
			}
			if run >= 5 {
				score += 3 + run - 5
			}
			run = 1
		}
		// 1:1:3:1:1 finder-like pattern with 4 light modules on one side.
		for i := 0; i+11 <= q.size; i++ {
			a := []bool{true, false, true, true, true, false, true, false, false, false, false}
			b := []bool{false, false, false, false, true, false, true, true, true, false, true}
			matchA, matchB := true, true
			for k := 0; k < 11; k++ {
				v := get(i + k)
				matchA = matchA && v == a[k]
				matchB = matchB && v == b[k]
			}
			if matchA {
				score += 40
			}
			if matchB {
				score += 40
			}
		}
	}
	for y := 0; y < q.size; y++ {
		line(func(i int) bool { return q.modules[y][i] })
	}
	for x := 0; x < q.size; x++ {
		line(func(i int) bool { return q.modules[i][x] })
	}
	dark := 0
	for y := 0; y < q.size; y++ {
		for x := 0; x < q.size; x++ {
			if q.modules[y][x] {
				dark++
			}
			if x+1 < q.size && y+1 < q.size {
				c := q.modules[y][x]
				if c == q.modules[y][x+1] && c == q.modules[y+1][x] && c == q.modules[y+1][x+1] {
					score += 3
				}
			}
		}
	}
	total := q.size * q.size
	k := (abs(dark*20-total*10) + total - 1) / total
	score += max(0, k-1) * 10
	return score
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// Terminal renders the code with half-block characters, two module rows per
// text line, black on white with a quiet zone, so it scans on dark terminals.
func (q QR) Terminal() string {
	const quiet = 2
	dark := func(x, y int) bool {
		x -= quiet
		y -= quiet
		return x >= 0 && y >= 0 && x < q.Size && y < q.Size && q.Modules[y][x]
	}
	var out strings.Builder
	total := q.Size + 2*quiet
	for y := 0; y < total; y += 2 {
		out.WriteString("\x1b[30;47m")
		for x := 0; x < total; x++ {
			top, bottom := dark(x, y), dark(x, y+1)
			switch {
			case top && bottom:
				out.WriteString("█")
			case top:
				out.WriteString("▀")
			case bottom:
				out.WriteString("▄")
			default:
				out.WriteString(" ")
			}
		}
		out.WriteString("\x1b[0m\n")
	}
	return out.String()
}
