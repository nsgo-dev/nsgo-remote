package dbus

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
)

// ObjectPath is a value of D-Bus's object path type, o.
type ObjectPath string

// Signature is a value of D-Bus's signature type, g.
type Signature string

// UnixFD is a value of D-Bus's file descriptor type, h: a descriptor to pass
// in a message sent, or one received, which the receiver then owns.
type UnixFD int

// Variant is a value of D-Bus's variant type, v: a value with its own
// signature.
type Variant struct {
	Sig   Signature
	Value any
}

// MakeVariant returns v as a variant of the signature its Go type implies.
func MakeVariant(v any) Variant {
	sig, err := SignatureOf(v)
	if err != nil {
		panic(err)
	}
	return Variant{Sig: Signature(sig), Value: v}
}

// SignatureOf returns the D-Bus signature of v's Go type: Go's integer,
// float, bool and string types, the named types of this package, slices,
// maps and Variant.
func SignatureOf(v any) (string, error) {
	switch v.(type) {
	case Variant:
		return "v", nil
	case ObjectPath:
		return "o", nil
	case Signature:
		return "g", nil
	case UnixFD:
		return "h", nil
	}
	return sigOf(reflect.TypeOf(v))
}

func sigOf(t reflect.Type) (string, error) {
	if t == nil {
		return "", errors.New("dbus: no signature for nil")
	}
	switch t {
	case reflect.TypeFor[Variant](), reflect.TypeFor[any]():
		return "v", nil
	case reflect.TypeFor[ObjectPath]():
		return "o", nil
	case reflect.TypeFor[Signature]():
		return "g", nil
	case reflect.TypeFor[UnixFD]():
		return "h", nil
	}
	switch t.Kind() {
	case reflect.Uint8:
		return "y", nil
	case reflect.Bool:
		return "b", nil
	case reflect.Int16:
		return "n", nil
	case reflect.Uint16:
		return "q", nil
	case reflect.Int32, reflect.Int:
		return "i", nil
	case reflect.Uint32, reflect.Uint:
		return "u", nil
	case reflect.Int64:
		return "x", nil
	case reflect.Uint64:
		return "t", nil
	case reflect.Float64, reflect.Float32:
		return "d", nil
	case reflect.String:
		return "s", nil
	case reflect.Slice:
		e, err := sigOf(t.Elem())
		return "a" + e, err
	case reflect.Map:
		k, err := sigOf(t.Key())
		if err != nil {
			return "", err
		}
		v, err := sigOf(t.Elem())
		return "a{" + k + v + "}", err
	}
	return "", fmt.Errorf("dbus: no signature for %v", t)
}

// splitSig returns the first complete type of sig and the rest.
func splitSig(sig string) (string, string, error) {
	if sig == "" {
		return "", "", errors.New("dbus: empty signature")
	}
	switch sig[0] {
	case 'a':
		e, rest, err := splitSig(sig[1:])
		return "a" + e, rest, err
	case '(', '{':
		end := byte(')')
		if sig[0] == '{' {
			end = '}'
		}
		depth := 0
		for i := 0; i < len(sig); i++ {
			switch sig[i] {
			case '(', '{':
				depth++
			case ')', '}':
				depth--
				if depth == 0 {
					if sig[i] != end {
						return "", "", fmt.Errorf("dbus: bad signature %q", sig)
					}
					return sig[:i+1], sig[i+1:], nil
				}
			}
		}
		return "", "", fmt.Errorf("dbus: unbalanced signature %q", sig)
	case 'y', 'b', 'n', 'q', 'i', 'u', 'x', 't', 'd', 's', 'o', 'g', 'v', 'h':
		return sig[:1], sig[1:], nil
	}
	return "", "", fmt.Errorf("dbus: unknown type %q in signature", sig[0])
}

// splitAll returns sig's complete types.
func splitAll(sig string) ([]string, error) {
	var types []string
	for sig != "" {
		t, rest, err := splitSig(sig)
		if err != nil {
			return nil, err
		}
		types = append(types, t)
		sig = rest
	}
	return types, nil
}

func alignment(t byte) int {
	switch t {
	case 'y', 'g', 'v':
		return 1
	case 'n', 'q':
		return 2
	case 'x', 't', 'd', '(', '{':
		return 8
	}
	return 4
}

// encoder writes values in little-endian D-Bus wire format, aligned from
// the start of the message.
type encoder struct {
	buf []byte
	fds []int
}

func (e *encoder) align(n int) {
	for len(e.buf)%n != 0 {
		e.buf = append(e.buf, 0)
	}
}

func (e *encoder) u32(v uint32) {
	e.align(4)
	e.buf = binary.LittleEndian.AppendUint32(e.buf, v)
}

func (e *encoder) str(s string) {
	e.u32(uint32(len(s)))
	e.buf = append(e.buf, s...)
	e.buf = append(e.buf, 0)
}

func (e *encoder) sig(s string) {
	e.buf = append(e.buf, byte(len(s)))
	e.buf = append(e.buf, s...)
	e.buf = append(e.buf, 0)
}

// values writes vals by sig's complete types.
func (e *encoder) values(sig string, vals []any) error {
	types, err := splitAll(sig)
	if err != nil {
		return err
	}
	if len(types) != len(vals) {
		return fmt.Errorf("dbus: signature %q takes %d values, not %d", sig, len(types), len(vals))
	}
	for i, t := range types {
		if err := e.value(t, vals[i]); err != nil {
			return err
		}
	}
	return nil
}

func (e *encoder) value(t string, v any) error {
	rv := reflect.ValueOf(v)
	if t[0] != 'v' && rv.Kind() == reflect.Interface {
		rv = rv.Elem()
	}
	bad := func() error { return fmt.Errorf("dbus: cannot write %T as %s", v, t) }
	switch t[0] {
	case 'y':
		n, ok := unsigned(rv)
		if !ok {
			return bad()
		}
		e.buf = append(e.buf, byte(n))
	case 'b':
		if rv.Kind() != reflect.Bool {
			return bad()
		}
		b := uint32(0)
		if rv.Bool() {
			b = 1
		}
		e.u32(b)
	case 'n', 'q':
		n, ok := integer(rv)
		if !ok {
			return bad()
		}
		e.align(2)
		e.buf = binary.LittleEndian.AppendUint16(e.buf, uint16(n))
	case 'i', 'u', 'h':
		n, ok := integer(rv)
		if !ok {
			return bad()
		}
		if t[0] == 'h' {
			e.fds = append(e.fds, int(n))
			n = int64(len(e.fds) - 1)
		}
		e.u32(uint32(n))
	case 'x', 't':
		n, ok := integer(rv)
		if !ok {
			return bad()
		}
		e.align(8)
		e.buf = binary.LittleEndian.AppendUint64(e.buf, uint64(n))
	case 'd':
		if !rv.CanFloat() {
			return bad()
		}
		e.align(8)
		e.buf = binary.LittleEndian.AppendUint64(e.buf, math.Float64bits(rv.Float()))
	case 's', 'o':
		if rv.Kind() != reflect.String {
			return bad()
		}
		e.str(rv.String())
	case 'g':
		if rv.Kind() != reflect.String {
			return bad()
		}
		e.sig(rv.String())
	case 'v':
		vr, ok := v.(Variant)
		if !ok {
			if v == nil {
				return bad()
			}
			vr = MakeVariant(v)
		}
		e.sig(string(vr.Sig))
		return e.value(string(vr.Sig), vr.Value)
	case 'a':
		return e.array(t[1:], rv, bad)
	case '(':
		fields, err := splitAll(t[1 : len(t)-1])
		if err != nil {
			return err
		}
		if rv.Kind() != reflect.Slice || rv.Len() != len(fields) {
			return bad()
		}
		e.align(8)
		for i, f := range fields {
			if err := e.value(f, rv.Index(i).Interface()); err != nil {
				return err
			}
		}
	default:
		return bad()
	}
	return nil
}

func (e *encoder) array(elem string, rv reflect.Value, bad func() error) error {
	e.u32(0)
	at := len(e.buf) - 4
	e.align(alignment(elem[0]))
	start := len(e.buf)
	if elem[0] == '{' {
		kt, vt, err := splitSig(elem[1 : len(elem)-1])
		if err != nil {
			return err
		}
		if rv.IsValid() && rv.Kind() != reflect.Map {
			return bad()
		}
		var keys []reflect.Value
		if rv.IsValid() {
			keys = rv.MapKeys()
		}
		slices.SortFunc(keys, func(a, b reflect.Value) int {
			return strings.Compare(fmt.Sprint(a.Interface()), fmt.Sprint(b.Interface()))
		})
		for _, k := range keys {
			e.align(8)
			if err := e.value(kt, k.Interface()); err != nil {
				return err
			}
			if err := e.value(vt, rv.MapIndex(k).Interface()); err != nil {
				return err
			}
		}
	} else {
		if !rv.IsValid() {
			// A nil array is empty.
		} else if rv.Kind() != reflect.Slice {
			return bad()
		} else if elem == "y" && rv.Type().Elem().Kind() == reflect.Uint8 {
			e.buf = append(e.buf, rv.Bytes()...)
		} else {
			for i := range rv.Len() {
				if err := e.value(elem, rv.Index(i).Interface()); err != nil {
					return err
				}
			}
		}
	}
	binary.LittleEndian.PutUint32(e.buf[at:], uint32(len(e.buf)-start))
	return nil
}

func integer(rv reflect.Value) (int64, bool) {
	switch {
	case rv.CanInt():
		return rv.Int(), true
	case rv.CanUint():
		return int64(rv.Uint()), true
	}
	return 0, false
}

func unsigned(rv reflect.Value) (uint64, bool) {
	n, ok := integer(rv)
	return uint64(n), ok
}

// decoder reads values in D-Bus wire format, aligned from the start of the
// message.
type decoder struct {
	buf   []byte
	pos   int
	order binary.ByteOrder
	fds   []int
	depth int
}

var errShort = errors.New("dbus: message too short")

func (d *decoder) align(n int) error {
	p := (d.pos + n - 1) / n * n
	if p > len(d.buf) {
		return errShort
	}
	d.pos = p
	return nil
}

func (d *decoder) take(n int) ([]byte, error) {
	if n < 0 || d.pos+n > len(d.buf) {
		return nil, errShort
	}
	b := d.buf[d.pos : d.pos+n]
	d.pos += n
	return b, nil
}

func (d *decoder) u32() (uint32, error) {
	if err := d.align(4); err != nil {
		return 0, err
	}
	b, err := d.take(4)
	if err != nil {
		return 0, err
	}
	return d.order.Uint32(b), nil
}

func (d *decoder) str() (string, error) {
	n, err := d.u32()
	if err != nil {
		return "", err
	}
	b, err := d.take(int(n) + 1)
	if err != nil {
		return "", err
	}
	return string(b[:n]), nil
}

func (d *decoder) sig() (string, error) {
	b, err := d.take(1)
	if err != nil {
		return "", err
	}
	s, err := d.take(int(b[0]) + 1)
	if err != nil {
		return "", err
	}
	return string(s[:b[0]]), nil
}

// values reads values of sig's complete types.
func (d *decoder) values(sig string) ([]any, error) {
	types, err := splitAll(sig)
	if err != nil {
		return nil, err
	}
	vals := make([]any, len(types))
	for i, t := range types {
		if vals[i], err = d.value(t); err != nil {
			return nil, err
		}
	}
	return vals, nil
}

// value reads a value of complete type t: Go's integer types, float64, bool
// and string, this package's named types, []any for arrays and structs,
// map[string]any or map[any]any for dictionaries and Variant.
func (d *decoder) value(t string) (any, error) {
	d.depth++
	defer func() { d.depth-- }()
	if d.depth > 64 {
		return nil, errors.New("dbus: values nested too deep")
	}
	switch t[0] {
	case 'y':
		b, err := d.take(1)
		if err != nil {
			return nil, err
		}
		return b[0], nil
	case 'b':
		n, err := d.u32()
		return n != 0, err
	case 'n', 'q':
		if err := d.align(2); err != nil {
			return nil, err
		}
		b, err := d.take(2)
		if err != nil {
			return nil, err
		}
		if t[0] == 'n' {
			return int16(d.order.Uint16(b)), nil
		}
		return d.order.Uint16(b), nil
	case 'i':
		n, err := d.u32()
		return int32(n), err
	case 'u':
		return d.u32()
	case 'h':
		n, err := d.u32()
		if err != nil {
			return nil, err
		}
		if int(n) >= len(d.fds) {
			return nil, fmt.Errorf("dbus: file descriptor %d of %d", n, len(d.fds))
		}
		return UnixFD(d.fds[n]), nil
	case 'x', 't', 'd':
		if err := d.align(8); err != nil {
			return nil, err
		}
		b, err := d.take(8)
		if err != nil {
			return nil, err
		}
		n := d.order.Uint64(b)
		switch t[0] {
		case 'x':
			return int64(n), nil
		case 'd':
			return math.Float64frombits(n), nil
		}
		return n, nil
	case 's':
		return d.str()
	case 'o':
		s, err := d.str()
		return ObjectPath(s), err
	case 'g':
		s, err := d.sig()
		return Signature(s), err
	case 'v':
		s, err := d.sig()
		if err != nil {
			return nil, err
		}
		if inner, rest, err := splitSig(s); err != nil || rest != "" || inner == "" {
			return nil, fmt.Errorf("dbus: bad variant signature %q", s)
		}
		v, err := d.value(s)
		return Variant{Sig: Signature(s), Value: v}, err
	case 'a':
		return d.array(t[1:])
	case '(':
		if err := d.align(8); err != nil {
			return nil, err
		}
		return d.values(t[1 : len(t)-1])
	}
	return nil, fmt.Errorf("dbus: cannot read type %q", t)
}

func (d *decoder) array(elem string) (any, error) {
	n, err := d.u32()
	if err != nil {
		return nil, err
	}
	if err := d.align(alignment(elem[0])); err != nil {
		return nil, err
	}
	end := d.pos + int(n)
	if end > len(d.buf) {
		return nil, errShort
	}
	if elem[0] == '{' {
		kt, rest, err := splitSig(elem[1 : len(elem)-1])
		if err != nil {
			return nil, err
		}
		vt := rest
		strs := map[string]any{}
		other := map[any]any{}
		for d.pos < end {
			if err := d.align(8); err != nil {
				return nil, err
			}
			k, err := d.value(kt)
			if err != nil {
				return nil, err
			}
			v, err := d.value(vt)
			if err != nil {
				return nil, err
			}
			if s, ok := k.(string); ok && kt == "s" {
				strs[s] = v
			} else {
				other[k] = v
			}
		}
		if kt == "s" {
			return strs, nil
		}
		return other, nil
	}
	if elem == "y" {
		b, _ := d.take(int(n))
		return slices.Clone(b), nil
	}
	list := []any{}
	for d.pos < end {
		v, err := d.value(elem)
		if err != nil {
			return nil, err
		}
		list = append(list, v)
	}
	if d.pos != end {
		return nil, errors.New("dbus: array overruns its length")
	}
	return list, nil
}
