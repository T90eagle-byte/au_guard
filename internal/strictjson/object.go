package strictjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"unicode/utf8"
)

var (
	ErrInvalid  = errors.New("некорректный JSON")
	ErrTrailing = errors.New("требуется один объект")
)

// DecodeObject декодирует один объект из уже ограниченного вызывающим кодом буфера.
func DecodeObject(raw []byte, dst any) error {
	trimmed := bytes.TrimLeft(raw, " \t\r\n")
	if len(trimmed) == 0 || trimmed[0] != '{' || !utf8.Valid(trimmed) {
		return ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(trimmed))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return ErrInvalid
	}
	// После объекта допускаются только четыре пробельных символа JSON.
	if len(bytes.Trim(trimmed[d.InputOffset():], " \t\r\n")) != 0 {
		return ErrTrailing
	}
	return nil
}
