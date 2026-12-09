package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

func decodePlanMap(data []byte, dst any) error {
	scan := json.NewDecoder(bytes.NewReader(data))
	scan.UseNumber()
	first, err := scan.Token()
	if err != nil {
		return err
	}
	if first != json.Delim('{') {
		return errors.New("plan input must be a JSON object")
	}
	if err := scanObject(scan, 0); err != nil {
		return err
	}
	if _, err := scan.Token(); err != io.EOF {
		return errors.New("trailing JSON in plan input")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func scanObject(d *json.Decoder, depth int) error {
	if depth > 8 {
		return errors.New("plan JSON nesting exceeds limit")
	}
	seen := map[string]bool{}
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return err
		}
		key, ok := k.(string)
		if !ok {
			return errors.New("expected JSON key")
		}
		// The only nested struct is a desired release pin. Go JSON decoding
		// otherwise accepts case-insensitive aliases for tagged fields.
		if depth == 1 && key != "digest" && key != "requires" {
			return fmt.Errorf("invalid release pin field: %q", key)
		}
		if seen[key] {
			return fmt.Errorf("duplicate JSON key: %s", key)
		}
		seen[key] = true
		v, err := d.Token()
		if err != nil {
			return err
		}
		switch v {
		case json.Delim('{'):
			if err := scanObject(d, depth+1); err != nil {
				return err
			}
		case json.Delim('['):
			return errors.New("arrays are not permitted in plan input")
		case nil:
			return errors.New("null is not permitted in plan input")
		}
	}
	end, err := d.Token()
	if err != nil {
		return err
	}
	if end != json.Delim('}') {
		return errors.New("expected JSON object end")
	}
	return nil
}
