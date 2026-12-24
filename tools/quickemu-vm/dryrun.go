// dryrun.go: transversal --dry-run support for quickemu-vm.
//
// Dry-run is fail-closed: operations known to mutate state must either
// produce an explicit plan or reject the mode. Read-only operations keep
// their normal behaviour so `--dry-run` can be attached to a combined
// validation command without changing its result.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"os"
	"strconv"
	"sync"
)

// dryRun is stripped from argv once in main(); handlers inspect this
// instead of re-scanning operation-specific positional arguments.
var dryRun bool

// dryRunCapableOps have a validated no-write plan representation.
var dryRunCapableOps = map[string]bool{
	"delete":          true,
	"delete-disk":     true,
	"resize":          true,
	"export":          true,
	"clone":           true,
	"snapshot-policy": true,
	"rename":          true,
	"move":            true,
	"linked-clone":    true,
	"resize-commit":   true,
	"compact":         true,
	"convert":         true,
	"rekey":           true,
	"backup":          true,
	"backup-restore":  true,
	"backup-prune":    true,
	"import":          true,
	"ova-export":      true,
	"ova-import":      true,
	"autostart":       true,
	"shortcut":        true,
	"shortcut-delete": true,
	"trash-empty":     true,
	"trash-restore":   true,
	"wol":             true,
	"snapshot-create": true, "snapshot-apply": true, "snapshot-delete": true,
	"snapshot-rename": true, "snapshot-export": true, "snapshot-desc": true,
	"snapshot-register": true, "snapshot-unregister": true,
	"snapshot-consolidate": true, "snapshot-fork": true,
}

// mutatingVMOps is deliberately conservative. It includes operations
// with process/host side effects (wol, systemctl integration) as well
// as filesystem mutations; omission means the op is read-only.
var mutatingVMOps = map[string]bool{
	"backup": true, "backup-restore": true, "backup-prune": true,
	"export": true, "ova-export": true, "ova-import": true, "import": true,
	"autostart": true, "shortcut": true, "shortcut-delete": true,
	"trash-empty": true, "trash-restore": true, "wol": true,
	"delete-disk": true, "resize": true, "rekey": true,
	"resize-commit": true, "compact": true, "convert": true, "clone": true,
	"delete": true, "rename": true, "move": true, "linked-clone": true,
	"snapshot-create": true, "snapshot-apply": true, "snapshot-delete": true,
	"snapshot-rename": true, "snapshot-export": true, "snapshot-desc": true,
	"snapshot-register": true, "snapshot-unregister": true,
	"snapshot-policy": true, "snapshot-consolidate": true, "snapshot-fork": true,
}

// dryRunUnsupported reports whether op must be rejected before it can
// touch state. disk-check is read-only by default but mutating with
// --repair, so it is special-cased at the call site.
func dryRunUnsupported(op string, args []string) bool {
	if op == "disk-check" {
		for _, a := range args[2:] {
			if a == "--repair" {
				return true
			}
		}
		return false
	}
	return mutatingVMOps[op] && !dryRunCapableOps[op]
}

// dryOK emits the common plan marker plus operation-specific fields.
// Human output intentionally reads as a plan ("would ..."), while JSON
// keeps the same v1 envelope command as the real operation.
func dryOK(data map[string]any, lines ...string) int {
	data["dry"] = true
	for _, line := range lines {
		info(line)
	}
	okMap(data)
	return 0
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// qemuDiskVirtualSize is a read-only qemu-img info probe used by resize
// validation. LUKS images need the same --image-opts secret wiring as
// the resize invocation itself. The format matters: qcow2 resize rejects
// sizes outside its 512-byte granularity while raw files accept them.
func qemuDiskVirtualSize(disk string, imgArgs []string) (int64, string, error) {
	argv := []string{"info", "--output=json"}
	if len(imgArgs) > 0 {
		argv = append(argv, imgArgs...)
	} else {
		argv = append(argv, disk)
	}
	out, err := execCommand("qemu-img", argv...).Output()
	if err != nil {
		return 0, "", err
	}
	var info struct {
		VirtualSize int64  `json:"virtual-size"`
		Format      string `json:"format"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return 0, "", err
	}
	if info.VirtualSize <= 0 {
		return 0, "", fmt.Errorf("qemu-img reported no virtual size")
	}
	return info.VirtualSize, info.Format, nil
}

// qemuSizeSyntax is the small portion of qemu_strtosz grammar that
// changed across the QEMU versions quickemu supports. Hex scaling
// suffixes were deprecated in QEMU 6 and removed in 8.0; empty fraction
// heads (.5K) and the fixed-point rounding/underflow corrections landed
// in 8.1. The validator must follow the qemu-img binary actually present
// rather than one frozen grammar, or dry-run would reject sizes a modern
// qemu-img accepts (and accept sizes it rejects).
type qemuSizeSyntax struct {
	hexScaling     bool
	emptyFraction  bool
	modernFraction bool
}

var (
	qemuSizeSyntaxLegacy = qemuSizeSyntax{hexScaling: true}
	qemuSizeSyntax80     = qemuSizeSyntax{}
	qemuSizeSyntax81     = qemuSizeSyntax{emptyFraction: true, modernFraction: true}
)

func qemuSizeSyntaxForVersion(major, minor int) qemuSizeSyntax {
	switch {
	case major > 8 || (major == 8 && minor >= 1):
		return qemuSizeSyntax81
	case major == 8:
		return qemuSizeSyntax80
	default:
		return qemuSizeSyntaxLegacy
	}
}

var hostSizeSyntax struct {
	once sync.Once
	syn  qemuSizeSyntax
}

// hostQemuSizeSyntax probes `qemu-img --version`. Unparseable versions
// default to the modern grammar: QEMU 8.2 is the compatibility-matrix
// reference and every currently supported upstream release is newer.
func hostQemuSizeSyntax() qemuSizeSyntax {
	hostSizeSyntax.once.Do(func() {
		hostSizeSyntax.syn = qemuSizeSyntax81
		out, err := execCommand("qemu-img", "--version").Output()
		if err != nil {
			return
		}
		var major, minor int
		if n, err := fmt.Sscanf(string(out), "qemu-img version %d.%d", &major, &minor); err == nil && n == 2 {
			hostSizeSyntax.syn = qemuSizeSyntaxForVersion(major, minor)
		}
	})
	return hostSizeSyntax.syn
}

// parseQemuResizeSize parses sizes using the legacy QEMU 6.x grammar.
// Unit tests pin that grammar explicitly; the resize operation uses
// parseQemuResizeSizeForHost so the same input follows newer qemu-img.
func parseQemuResizeSize(spec string, current int64) (int64, error) {
	return parseQemuResizeSizeSyntax(spec, current, qemuSizeSyntaxLegacy)
}

func parseQemuResizeSizeForHost(spec string, current int64) (int64, error) {
	return parseQemuResizeSizeSyntax(spec, current, hostQemuSizeSyntax())
}

// parseQemuResizeSizeSyntax parses qemu-img's decimal/hexadecimal size
// syntax (bytes by default, case-insensitive single-letter binary
// suffixes K/M/G/T/P/E, optional leading +/- for relative resize) and
// applies the validation quickemu can know before touching the disk:
// malformed sizes and any shrink are rejected because quickemu does not
// pass qemu-img --shrink.
func parseQemuResizeSizeSyntax(spec string, current int64, syn qemuSizeSyntax) (int64, error) {
	if spec == "" {
		return 0, fmt.Errorf("size is empty")
	}
	// qemu-img resize inspects the first byte for relative mode before
	// its strtoull-like numeric parser sees the string. Consequently a
	// sign after leading whitespace is not relative mode (' +2M' is an
	// absolute positive size), while '+ 2M' is a valid relative size.
	size := spec
	relative, negative := false, false
	if size[0] == '+' || size[0] == '-' {
		relative = true
		negative = size[0] == '-'
		size = size[1:]
	}
	magnitude, err := parseQemuSizeBytesSyntax(size, syn)
	if err != nil {
		return 0, fmt.Errorf("size %q is not a qemu-img size", spec)
	}
	if magnitude > uint64(math.MaxInt64) {
		return 0, fmt.Errorf("size %q overflows qemu-img's int64 size", spec)
	}
	delta := int64(magnitude)
	target := delta
	if relative {
		if negative {
			target = current - delta
		} else {
			if delta > math.MaxInt64-current {
				return 0, fmt.Errorf("size %q overflows qemu-img's int64 size", spec)
			}
			target = current + delta
		}
	}
	if target <= 0 {
		return 0, fmt.Errorf("size %q does not produce a positive disk size", spec)
	}
	if target < current {
		return 0, fmt.Errorf("size %q would shrink the disk, but quickemu resize does not enable --shrink", spec)
	}
	return target, nil
}

func qemuSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}

func qemuDigit(c byte, base uint64) (uint64, bool) {
	var d byte
	switch {
	case c >= '0' && c <= '9':
		d = c - '0'
	case c >= 'a' && c <= 'f':
		d = c - 'a' + 10
	case c >= 'A' && c <= 'F':
		d = c - 'A' + 10
	default:
		return 0, false
	}
	if uint64(d) >= base {
		return 0, false
	}
	return uint64(d), true
}

// scanQemuUint consumes an unsigned integer in base 10 or 16. Overflow
// is a parse failure, matching strtoull ERANGE; callers do not need to
// distinguish it from malformed input because qemu-img rejects both.
func scanQemuUint(s string, pos int, base uint64) (uint64, int, bool) {
	start := pos
	val := uint64(0)
	overflow := false
	const maxUint64 = ^uint64(0)
	for pos < len(s) {
		d, ok := qemuDigit(s[pos], base)
		if !ok {
			break
		}
		if !overflow {
			if val > (maxUint64-d)/base {
				overflow = true
			} else {
				val = val*base + d
			}
		}
		pos++
	}
	if pos == start || overflow {
		return 0, pos, false
	}
	return val, pos, true
}

// scanQemuInteger implements the portion of strtoull relevant here:
// leading ASCII whitespace, one optional sign and then digits. A minus
// sign is reported separately because qemu_strtosz rejects negative
// values after seeing how much strtoull consumed.
func scanQemuInteger(s string, base uint64) (uint64, int, bool, bool, bool) {
	pos := 0
	for pos < len(s) && qemuSpace(s[pos]) {
		pos++
	}
	negative := false
	if pos < len(s) && (s[pos] == '+' || s[pos] == '-') {
		negative = s[pos] == '-'
		pos++
	}
	digits := pos
	val, end, ok := scanQemuUint(s, pos, base)
	return val, end, negative, ok, end > digits
}

// scanQemuHexInteger mirrors strtoull(..., 16), including its optional
// 0x prefix. With input such as "0x" (no hex digit after the prefix)
// strtoull consumes only the leading zero; the trailing x then makes
// the complete size invalid. Scaling suffixes on hex are deprecated by
// old qemu-img releases and rejected by new ones, but accepting them
// here keeps dry-run compatible with the older behavior quickemu may
// meet in the wild; malformed trailing input is still rejected.
func scanQemuHexInteger(s string) (uint64, int, bool, bool) {
	pos := 0
	for pos < len(s) && qemuSpace(s[pos]) {
		pos++
	}
	negative := false
	if pos < len(s) && (s[pos] == '+' || s[pos] == '-') {
		negative = s[pos] == '-'
		pos++
	}
	digits := pos
	if pos+2 < len(s) && s[pos] == '0' &&
		(s[pos+1] == 'x' || s[pos+1] == 'X') {
		if _, ok := qemuDigit(s[pos+2], 16); ok {
			digits = pos + 2
		}
	}
	val, end, ok := scanQemuUint(s, digits, 16)
	return val, end, negative, ok
}

// scanQemuFraction parses the decimal fraction beginning at the dot.
// A dot with no digits after it is simply skipped (so both '1.' and
// '1.M' parse); exponent notation is invalid rather than silently
// accepted. The float is returned before fixed-point conversion because
// QEMU 8.1+ treats a fraction rounded to exactly 1.0 as a carry into
// the integral part and clamps nonzero underflow to one fixed-point
// unit, while older releases did neither.
func scanQemuFraction(s string, pos int) (fraction float64, end int, ok bool, underflow bool) {
	if pos+1 >= len(s) || s[pos+1] < '0' || s[pos+1] > '9' {
		return 0, pos + 1, true, false
	}
	end = pos + 1
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end < len(s) && (s[end] == 'e' || s[end] == 'E') {
		ep := end + 1
		if ep < len(s) && (s[ep] == '+' || s[ep] == '-') {
			ep++
		}
		if ep < len(s) && s[ep] >= '0' && s[ep] <= '9' {
			return 0, end, false, false
		}
		// An incomplete exponent is not consumed by strtod: the E/e
		// remains available as the exabyte suffix (and any trailing
		// garbage is rejected afterwards).
	}
	parsed, err := strconv.ParseFloat(s[pos:end], 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, end, false, false
	}
	// A fraction cannot overflow (it starts with a dot), so ErrRange here
	// is underflow. Go does not report every nonzero decimal that rounds
	// to zero, so detect the digits as well: QEMU 8.1+ treats either case
	// as a nonzero fraction of one fixed-point unit; older releases reject
	// the strtod underflow.
	underflowed := errors.Is(err, strconv.ErrRange)
	if parsed == 0 && !underflowed {
		for i := pos + 1; i < end; i++ {
			if s[i] != '0' {
				underflowed = true
				break
			}
		}
	}
	return parsed, end, true, underflowed
}

func qemuSizeMultiplier(c byte) (uint64, bool) {
	switch c {
	case 'b', 'B':
		return 1, true
	case 'k', 'K':
		return 1 << 10, true
	case 'm', 'M':
		return 1 << 20, true
	case 'g', 'G':
		return 1 << 30, true
	case 't', 'T':
		return 1 << 40, true
	case 'p', 'P':
		return 1 << 50, true
	case 'e', 'E':
		return 1 << 60, true
	}
	return 0, false
}

// parseQemuSizeBytes reproduces the legacy qemu_strtosz invocation
// used by QEMU 6.x. The host path calls parseQemuSizeBytesSyntax with
// the versioned grammar instead.
func parseQemuSizeBytes(s string) (uint64, error) {
	return parseQemuSizeBytesSyntax(s, qemuSizeSyntaxLegacy)
}

// parseQemuSizeBytesSyntax reproduces qemu_strtosz(..., default 'B',
// unit 1024): exact uint64 integral parsing, hexadecimal input,
// fractions only when a binary-scale suffix makes fractional bytes
// meaningful, and round-half-up 64.64 fixed-point scaling. Trailing
// whitespace or any other unconsumed byte is invalid. Two pathological
// legacy inputs are deliberately stricter than QEMU <8.1: upstream
// acknowledges that fraction underflow and a decimal tail rounding to
// exactly 1.0 were misinterpreted there (in the worst case a scaled
// size degraded to the integral byte count). A planning validator must
// not bless an input whose meaning depends on those fixed bugs.
func parseQemuSizeBytesSyntax(s string, syn qemuSizeSyntax) (uint64, error) {
	inval := fmt.Errorf("invalid qemu-img size")
	val, end, negative, ok, hasDigits := scanQemuInteger(s, 10)
	if !ok && !hasDigits && syn.emptyFraction && !negative && end < len(s) && s[end] == '.' &&
		end+1 < len(s) && s[end+1] >= '0' && s[end+1] <= '9' {
		// QEMU 8.1+ accepts an empty fraction head (.5K). scanQemuInteger
		// leaves end at the dot after consuming whitespace/signs even when
		// there is no integral digit, so the fraction path below can parse
		// the same substring strtod would see.
		val, ok = 0, true
	}
	if !ok || negative {
		return 0, inval
	}
	valf := uint64(0)
	if val == 0 && end < len(s) && (s[end] == 'x' || s[end] == 'X') {
		hexVal, hexEnd, hexNegative, hexOK := scanQemuHexInteger(s)
		if !hexOK || hexNegative {
			return 0, inval
		}
		if hexEnd < len(s) && s[hexEnd] == '.' {
			return 0, inval
		}
		if !syn.hexScaling && hexEnd < len(s) {
			if _, isSuffix := qemuSizeMultiplier(s[hexEnd]); isSuffix {
				return 0, inval
			}
		}
		val, end = hexVal, hexEnd
	} else if end < len(s) && s[end] == '.' {
		var fraction float64
		var fracOK, underflow bool
		fraction, end, fracOK, underflow = scanQemuFraction(s, end)
		if !fracOK || (underflow && !syn.modernFraction) {
			return 0, inval
		}
		switch {
		case fraction == 1.0 && syn.modernFraction:
			// strtod can round a long .999… input to exactly 1.0. QEMU
			// 8.1+ carries that into the integer instead of rejecting or
			// depending on an out-of-range float→uint conversion.
			if val == ^uint64(0) {
				return 0, fmt.Errorf("qemu-img size overflow")
			}
			val++
		case fraction >= 1.0:
			return 0, inval
		default:
			valf = uint64(fraction * math.Ldexp(1, 64))
			if syn.modernFraction && valf == 0 && (fraction > 0.0 || underflow) {
				// Nonzero underflow still means a fraction was present:
				// modern qemu_strtosz keeps one fixed-point unit so the
				// byte-scale rejection below cannot lose it.
				valf = 1
			}
		}
	}
	mul := uint64(1)
	if end < len(s) {
		if m, ok := qemuSizeMultiplier(s[end]); ok {
			mul = m
			end++
		}
	}
	if end != len(s) {
		return 0, inval
	}
	if mul == 1 {
		if valf != 0 {
			return 0, inval
		}
	} else {
		// 64.64 fixed point × 64.0 integer -> 128.64 fixed point.
		// bits.Mul64 returns (high, low); the high word of the
		// fractional product is its whole-byte contribution and the
		// top bit of the low word implements round-half-up.
		high, low := bits.Mul64(val, mul)
		fracHigh, fracLow := bits.Mul64(valf, mul)
		sum, carry := bits.Add64(low, fracHigh, 0)
		high += carry
		round := fracLow >> 63
		sum, carry = bits.Add64(sum, round, 0)
		high += carry
		if high != 0 {
			return 0, fmt.Errorf("qemu-img size overflow")
		}
		val = sum
	}
	return val, nil
}
