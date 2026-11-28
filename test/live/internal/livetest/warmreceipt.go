// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package livetest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
)

var (
	errWarmReceiptSize      = errors.New("warm receipt exceeds 1 MiB")
	errWarmReceiptJSON      = errors.New("warm receipt must be one valid JSON value")
	errWarmReceiptDuplicate = errors.New("duplicate warm receipt member")
	errWarmReceiptField     = errors.New("noncanonical warm receipt field")
	errWarmReceiptArray     = errors.New("unexpected warm receipt array")
)

// DecodeWarmReceipt rejects duplicate members before typed decoding can erase
// them. This boundary is shared by the expected contract and observed receipt.
func DecodeWarmReceipt(reader io.Reader, into any) error {
	body, err := io.ReadAll(io.LimitReader(reader, (1<<20)+1))
	if err != nil {
		return err
	}

	if len(body) > 1<<20 {
		return errWarmReceiptSize
	}

	if !json.Valid(body) {
		return errWarmReceiptJSON
	}

	scan := json.NewDecoder(bytes.NewReader(body))

	if err := walkWarmReceipt(scan, reflect.TypeOf(into)); err != nil {
		return err
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()

	return decoder.Decode(into)
}

func walkWarmReceipt(scan *json.Decoder, schema reflect.Type) error {
	if schema == nil {
		return errWarmReceiptJSON
	}

	for schema.Kind() == reflect.Pointer {
		schema = schema.Elem()
	}

	token, err := scan.Token()
	if err != nil {
		return err
	}

	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}

	seen := map[string]bool{}

	for scan.More() {
		var child reflect.Type

		if delim == '{' {
			child, err = warmReceiptMember(scan, schema, seen)
			if err != nil {
				return err
			}
		} else {
			if schema.Kind() != reflect.Slice && schema.Kind() != reflect.Array {
				return errWarmReceiptArray
			}

			child = schema.Elem()
		}

		if err := walkWarmReceipt(scan, child); err != nil {
			return err
		}
	}

	_, err = scan.Token()

	return err
}

func warmReceiptMember(scan *json.Decoder, schema reflect.Type, seen map[string]bool) (reflect.Type, error) {
	token, err := scan.Token()
	if err != nil {
		return nil, err
	}

	key, ok := token.(string)
	if !ok {
		return nil, errWarmReceiptJSON
	}

	if seen[key] {
		return nil, fmt.Errorf("%w %q", errWarmReceiptDuplicate, key)
	}

	seen[key] = true
	// Exact JSON tags are the whitelist; case-folded aliases are not fields.
	if schema.Kind() == reflect.Map {
		return schema.Elem(), nil
	}

	if schema.Kind() == reflect.Struct {
		for field := range schema.Fields() {
			if strings.Split(field.Tag.Get("json"), ",")[0] == key {
				return field.Type, nil
			}
		}
	}

	return nil, fmt.Errorf("%w %q", errWarmReceiptField, key)
}
