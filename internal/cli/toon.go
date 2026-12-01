package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"github.com/toon-format/toon-go"
)

// writeTOON writes v as one TOON document, the compact format meant for agents.
// It encodes exactly the data writeJSON would: v is marshalled to JSON first, so
// json tags, omitempty and custom marshallers decide the shape, and the JSON key
// order is kept. Uniform arrays of objects come out in TOON's tabular form.
func writeTOON(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tv, err := decodeOrdered(dec)
	if err != nil {
		return err
	}
	out, err := toon.MarshalString(tv)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, out+"\n")
	return err
}

// decodeOrdered reads one JSON value from dec into the types toon encodes,
// keeping object field order.
func decodeOrdered(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		if t == '[' {
			arr := []any{}
			for dec.More() {
				e, err := decodeOrdered(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, e)
			}
			_, err := dec.Token() // ]
			return arr, err
		}
		var fields []toon.Field
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return nil, err
			}
			val, err := decodeOrdered(dec)
			if err != nil {
				return nil, err
			}
			fields = append(fields, toon.Field{Key: k.(string), Value: val})
		}
		_, err := dec.Token() // }
		return toon.NewObject(fields...), err
	case json.Number:
		if i, err := strconv.ParseInt(t.String(), 10, 64); err == nil {
			return i, nil
		}
		f, err := t.Float64()
		if err != nil {
			return nil, fmt.Errorf("toon: number %s: %w", t, err)
		}
		return f, nil
	default: // string, bool, nil
		return tok, nil
	}
}
