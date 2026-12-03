package configtui

import (
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/MattCheramie/GopherTrunk/internal/configbuilder"
)

// displayValue renders a field's current value for the form row.
func displayValue(fv reflect.Value, r formRow) string {
	switch r.kind {
	case kindSelect:
		cur := fmt.Sprint(scalarString(fv))
		for _, o := range r.options {
			if o.Value == cur {
				return o.Label
			}
		}
		if cur == "" {
			return "(unset)"
		}
		return cur
	case kindText:
		s := fv.String()
		if s == "" {
			return "(empty)"
		}
		return s
	case kindNumber:
		return scalarString(fv)
	case kindHz:
		return configbuilder.HzToDisplay(uint32(fv.Uint()))
	case kindBool:
		if fv.Bool() {
			return "[x] yes"
		}
		return "[ ] no"
	case kindBoolPtr:
		if fv.IsNil() {
			return "(default)"
		}
		if fv.Elem().Bool() {
			return "yes"
		}
		return "no"
	case kindNumberPtr:
		if fv.IsNil() {
			return "(unset)"
		}
		return scalarString(fv.Elem())
	case kindStringList:
		n := fv.Len()
		if n == 0 {
			return "(none)"
		}
		return strings.Join(stringSlice(fv), ", ")
	case kindNumberList:
		if fv.Len() == 0 {
			return "(none)"
		}
		return strings.Join(numberSlice(fv), ", ")
	case kindFreqList:
		n := fv.Len()
		if n == 0 {
			return "(none)"
		}
		return fmt.Sprintf("%d freq(s)", n)
	case kindList:
		return fmt.Sprintf("%d item(s)  →", fv.Len())
	case kindStruct:
		return "edit  →"
	case kindPtr:
		if fv.IsNil() {
			return "(none)"
		}
		return "set  →"
	case kindMap:
		return fmt.Sprintf("%d set  →", nonDefaultMapCount(fv))
	case kindIntMap:
		if fv.Len() == 0 {
			return "(none)"
		}
		return intMapText(fv)
	case kindUnsupported:
		return "(unsupported — edit in file)"
	}
	return ""
}

// editText returns the raw text to seed an inline editor for a row.
func editText(fv reflect.Value, r formRow) string {
	switch r.kind {
	case kindHz:
		if fv.Uint() == 0 {
			return ""
		}
		return configbuilder.HzToDisplay(uint32(fv.Uint()))
	case kindFreqList:
		parts := make([]string, fv.Len())
		for i := 0; i < fv.Len(); i++ {
			parts[i] = configbuilder.HzToDisplay(uint32(fv.Index(i).Uint()))
		}
		return strings.Join(parts, ", ")
	case kindStringList:
		return strings.Join(stringSlice(fv), ", ")
	case kindNumberList:
		return strings.Join(numberSlice(fv), ", ")
	case kindIntMap:
		return intMapText(fv)
	case kindNumber:
		return scalarString(fv)
	case kindNumberPtr:
		if fv.IsNil() {
			return ""
		}
		return scalarString(fv.Elem())
	default:
		return fv.String()
	}
}

// commitText applies an edited string to the field value.
func commitText(fv reflect.Value, r formRow, text string) error {
	switch r.kind {
	case kindText, kindSelect:
		fv.SetString(text)
	case kindHz:
		fv.SetUint(uint64(configbuilder.ParseHz(text)))
	case kindFreqList:
		hz := configbuilder.ParseFreqList(text)
		out := reflect.MakeSlice(fv.Type(), len(hz), len(hz))
		for i, h := range hz {
			out.Index(i).SetUint(uint64(h))
		}
		fv.Set(out)
	case kindStringList:
		parts := []string{}
		for _, p := range strings.Split(text, ",") {
			if t := strings.TrimSpace(p); t != "" {
				parts = append(parts, t)
			}
		}
		out := reflect.MakeSlice(fv.Type(), len(parts), len(parts))
		for i, p := range parts {
			out.Index(i).SetString(p)
		}
		if len(parts) == 0 {
			fv.Set(reflect.Zero(fv.Type())) // nil so YAML omits empty list
		} else {
			fv.Set(out)
		}
	case kindNumberList:
		var vals []string
		for _, p := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
			if t := strings.TrimSpace(p); t != "" {
				vals = append(vals, t)
			}
		}
		out := reflect.MakeSlice(fv.Type(), len(vals), len(vals))
		el := fv.Type().Elem()
		for i, v := range vals {
			switch el.Kind() {
			case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil {
					return fmt.Errorf("%q is not a whole number", v)
				}
				out.Index(i).SetInt(n)
			default:
				n, err := strconv.ParseUint(v, 10, 64)
				if err != nil {
					return fmt.Errorf("%q is not a non-negative whole number", v)
				}
				out.Index(i).SetUint(n)
			}
		}
		if len(vals) == 0 {
			fv.Set(reflect.Zero(fv.Type())) // nil so YAML omits empty list
		} else {
			fv.Set(out)
		}
	case kindIntMap:
		return setIntMap(fv, text)
	case kindNumber:
		return setNumber(fv, text)
	case kindNumberPtr:
		// Empty clears to nil (unset); otherwise parse into a fresh element and
		// point at it, so the tri-state (unset vs a concrete value incl. 0) round-trips.
		if strings.TrimSpace(text) == "" {
			fv.Set(reflect.Zero(fv.Type()))
			return nil
		}
		elem := reflect.New(fv.Type().Elem())
		if err := setNumber(elem.Elem(), text); err != nil {
			return err
		}
		fv.Set(elem)
	}
	return nil
}

func setNumber(fv reflect.Value, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		fv.Set(reflect.Zero(fv.Type()))
		return nil
	}
	switch fv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return err
		}
		fv.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(text, 10, 64)
		if err != nil {
			return err
		}
		fv.SetUint(n)
	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return err
		}
		fv.SetFloat(n)
	}
	return nil
}

// cycleSelect advances a select field to the next/previous option.
func cycleSelect(fv reflect.Value, r formRow, dir int) {
	if len(r.options) == 0 {
		return
	}
	cur := scalarString(fv)
	idx := 0
	for i, o := range r.options {
		if o.Value == cur {
			idx = i
			break
		}
	}
	idx = (idx + dir + len(r.options)) % len(r.options)
	val := r.options[idx].Value
	if fv.Kind() == reflect.String {
		fv.SetString(val)
	} else {
		_ = setNumber(fv, val)
	}
}

func toggleBool(fv reflect.Value) { fv.SetBool(!fv.Bool()) }

// cycleBoolPtr cycles a *bool through default(nil)/true/false.
func cycleBoolPtr(fv reflect.Value) {
	switch {
	case fv.IsNil():
		b := true
		fv.Set(reflect.ValueOf(&b))
	case fv.Elem().Bool():
		b := false
		fv.Set(reflect.ValueOf(&b))
	default:
		fv.Set(reflect.Zero(fv.Type()))
	}
}

// ---- small reflect helpers ----

func scalarString(fv reflect.Value) string {
	switch fv.Kind() {
	case reflect.String:
		return fv.String()
	case reflect.Bool:
		return strconv.FormatBool(fv.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(fv.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(fv.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		return strconv.FormatFloat(fv.Float(), 'g', -1, 64)
	}
	return ""
}

func stringSlice(fv reflect.Value) []string {
	out := make([]string, fv.Len())
	for i := range out {
		out[i] = fv.Index(i).String()
	}
	return out
}

func nonDefaultMapCount(fv reflect.Value) int {
	if fv.IsNil() {
		return 0
	}
	return fv.Len()
}

// numberSlice renders an integer slice's elements as decimal strings.
func numberSlice(fv reflect.Value) []string {
	out := make([]string, fv.Len())
	for i := range out {
		out[i] = scalarString(fv.Index(i))
	}
	return out
}

// intMapText renders a map[string]int as "NAME=value, …" in key order
// (sdr.devices[].gain_elements, e.g. "LNA=15, MIX=15, VGA=5").
func intMapText(fv reflect.Value) string {
	keys := make([]string, 0, fv.Len())
	for _, k := range fv.MapKeys() {
		keys = append(keys, k.String())
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, fv.MapIndex(reflect.ValueOf(k)).Int())
	}
	return strings.Join(parts, ", ")
}

// setIntMap parses intMapText's form back into a map[string]int. Empty text
// clears the map (nil, so YAML omits it).
func setIntMap(fv reflect.Value, text string) error {
	out := reflect.MakeMap(fv.Type())
	for _, p := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' }) {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		name, val, ok := strings.Cut(p, "=")
		if !ok {
			name, val, ok = strings.Cut(p, ":")
		}
		name, val = strings.TrimSpace(name), strings.TrimSpace(val)
		if !ok || name == "" {
			return fmt.Errorf("%q: want NAME=value", p)
		}
		n, err := strconv.Atoi(val)
		if err != nil {
			return fmt.Errorf("%q is not a whole number", val)
		}
		out.SetMapIndex(reflect.ValueOf(name), reflect.ValueOf(n))
	}
	if out.Len() == 0 {
		fv.Set(reflect.Zero(fv.Type()))
		return nil
	}
	fv.Set(out)
	return nil
}
