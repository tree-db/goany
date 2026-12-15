package library

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/types"
	"io"
	"os"
)

type binding struct {
	Go     string   `json:"go"`
	Native string   `json:"native"`
	Params []string `json:"params"`
	Result string   `json:"result"`
}

// encoding/json accepts duplicate keys and case-insensitive field names.
// Avoid ambiguous overrides in a manifest that changes the call graph.
func (b *binding) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return fmt.Errorf("expected binding object")
	}
	fields := map[string]any{"go": &b.Go, "native": &b.Native, "params": &b.Params, "result": &b.Result}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		name, ok := key.(string)
		if !ok || fields[name] == nil {
			return fmt.Errorf("unknown or duplicate binding field %v", key)
		}
		if err := dec.Decode(fields[name]); err != nil {
			return err
		}
		delete(fields, name)
	}
	if len(fields) != 0 {
		return fmt.Errorf("incomplete binding")
	}
	_, err := dec.Token()
	return err
}

func (p *program) bind(path string) error {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var bindings []binding
	if err = dec.Decode(&bindings); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF || bindings == nil {
		return fmt.Errorf("expected one bindings array")
	}
	used := make(map[string]bool)
	for _, entry := range bindings {
		f, ok := p.pkg.Types.Scope().Lookup(entry.Go).(*types.Func)
		if !ok || p.bound[f] != "" || used[entry.Native] || !safeName(entry.Native) || entry.Native == "goany" {
			return fmt.Errorf("invalid or duplicate binding %q to %q", entry.Go, entry.Native)
		}
		sig := f.Type().(*types.Signature)
		if sig.TypeParams().Len() != 0 || sig.Variadic() || sig.Results().Len() != 1 || !matches(sig.Results().At(0), entry.Result) || entry.Params == nil || len(entry.Params) != sig.Params().Len() {
			return fmt.Errorf("signature mismatch for %s", entry.Go)
		}
		for i, a := range entry.Params {
			if !matches(sig.Params().At(i), a) {
				return fmt.Errorf("parameter %d mismatch for %s", i, entry.Go)
			}
		}
		p.bound[f] = entry.Native
		used[entry.Native] = true
	}
	return nil
}

func matches(v *types.Var, s string) bool {
	// Canonicalize byte to uint8 and reject defined scalar types.
	basic, ok := types.Unalias(v.Type()).(*types.Basic)
	return ok && scalar(basic, false) != "" && types.Typ[basic.Kind()].Name() == s
}
