package codec

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"time"
)

// Built-in codecs. json, gob and unixtime have the names gorm uses for its
// serializers, so a `gorm:"serializer:json"` model works unchanged.
func init() {
	Register("json", jsonCodec{})
	Register("gob", gobCodec{})
	Register("unixtime", unixTimeCodec{})
	Register("text", textCodec{})
}

// jsonCodec stores a field as JSON text.
type jsonCodec struct{}

func (jsonCodec) Encode(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return string(b), nil // a string binds to a TEXT column; []byte would bind as BLOB
}

func (jsonCodec) Decode(src any, dst any) error {
	switch n := src.(type) {
	case int64, float64:
		// SQLite gives a column declared JSON numeric affinity, so an encoded
		// number comes back as a number.
		src = fmt.Sprint(n)
	}
	b, err := coerce[[]byte](src)
	if err != nil || len(b) == 0 {
		return err
	}
	return json.Unmarshal(b, dst)
}

func (jsonCodec) StorageKind() StorageKind { return StoreText }

// EncodesNothing reports whether stored, a value's JSON, is null, which a nullable column
// stores as NULL.
func (jsonCodec) EncodesNothing(_, stored any) bool { return stored == "null" }

// Deterministic is true: encoding/json sorts the keys of a map.
func (jsonCodec) Deterministic() bool { return true }

// gobCodec stores a field as gob-encoded bytes.
type gobCodec struct{}

func (gobCodec) Encode(v any) (any, error) {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (gobCodec) Decode(src any, dst any) error {
	b, err := coerce[[]byte](src)
	if err != nil || len(b) == 0 {
		return err
	}
	return gob.NewDecoder(bytes.NewReader(b)).Decode(dst)
}

func (gobCodec) StorageKind() StorageKind { return StoreBlob }

// unixTimeCodec stores a time.Time as a Unix-seconds integer. The zero
// time.Time is stored as 0 and 0 reads back as the zero time.Time, so a zero
// field round-trips (the instant 1970-01-01T00:00:00Z reads back as zero too);
// a nil or zero *time.Time is stored as NULL.
type unixTimeCodec struct{}

func (unixTimeCodec) Encode(v any) (any, error) {
	switch t := v.(type) {
	case time.Time:
		if t.IsZero() {
			return int64(0), nil
		}
		return t.Unix(), nil
	case *time.Time:
		if t == nil || t.IsZero() {
			return nil, nil
		}
		return t.Unix(), nil
	}
	return nil, fmt.Errorf("codec: unixtime needs a time.Time, got %T", v)
}

func (unixTimeCodec) Decode(src any, dst any) error {
	if src == nil {
		return nil
	}
	sec, err := coerce[int64](src)
	if err != nil {
		return fmt.Errorf("codec: unixtime needs an integer, got %T", src)
	}
	var t time.Time
	if sec != 0 {
		t = time.Unix(sec, 0).UTC()
	}
	switch p := dst.(type) {
	case *time.Time:
		*p = t
	case **time.Time:
		*p = &t
	default:
		return fmt.Errorf("codec: unixtime dst is %T, want *time.Time", dst)
	}
	return nil
}

func (unixTimeCodec) StorageKind() StorageKind { return StoreInteger }

// Deterministic is true.
func (unixTimeCodec) Deterministic() bool { return true }
