package kilatgo

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
)

// Map is a shortcut for map[string]any (Fiber-compatible).
type Map map[string]any

// Error represents a structured HTTP error with status code (Fiber-compatible).
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"error"`
}

func (e *Error) Error() string {
	return e.Message
}

// NewError creates a new Fiber-compatible HTTP Error.
func NewError(code int, message ...string) *Error {
	msg := http.StatusText(code)
	if len(message) > 0 && message[0] != "" {
		msg = message[0]
	}
	return &Error{Code: code, Message: msg}
}

// Bind provides Fiber v3 unified request binding from JSON, Query, URI/Params, Header, Cookie, Form, or All.
type Bind struct {
	c *Ctx
}

// Bind returns a unified request binder for this context (Fiber v3 parity).
func (c *Ctx) Bind() *Bind {
	return &Bind{c: c}
}

// JSON decodes JSON body into dst.
func (b *Bind) JSON(dst any) error {
	return b.c.BindJSON(dst)
}

// XML decodes XML body into dst.
func (b *Bind) XML(dst any) error {
	raw, err := b.c.Body()
	if err != nil {
		return err
	}
	return xml.Unmarshal(raw, dst)
}

// Body decodes JSON, Form, or XML body based on Content-Type.
func (b *Bind) Body(dst any) error {
	ct := strings.ToLower(b.c.Request.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/x-www-form-urlencoded") || strings.Contains(ct, "multipart/form-data") {
		return b.Form(dst)
	}
	if strings.Contains(ct, "xml") {
		return b.XML(dst)
	}
	return b.c.BindJSON(dst)
}

// Query binds URL query parameters into a struct using `query` (or `json`) struct tags.
func (b *Bind) Query(dst any) error {
	return bindStructFromLookup(dst, []string{"query", "json"}, func(key string) (string, bool) {
		v := b.c.Query(key)
		if v == "" {
			// Check if key exists in rawQuery
			if b.c.rawQuery == "" {
				return "", false
			}
			vals := b.c.Queries()
			val, ok := vals[key]
			return val, ok
		}
		return v, true
	})
}

// URI binds path parameters (:id, etc.) into a struct using `uri` / `params` / `json` struct tags.
func (b *Bind) URI(dst any) error {
	return bindStructFromLookup(dst, []string{"uri", "params", "param", "json"}, func(key string) (string, bool) {
		for i := range b.c.params {
			if b.c.params[i].Key == key {
				return b.c.params[i].Value, true
			}
		}
		return "", false
	})
}

// Params is an alias for URI.
func (b *Bind) Params(dst any) error {
	return b.URI(dst)
}

// Header binds request headers into a struct using `header` / `reqHeader` struct tags.
func (b *Bind) Header(dst any) error {
	return bindStructFromLookup(dst, []string{"header", "reqHeader"}, func(key string) (string, bool) {
		v := b.c.Request.Header.Get(key)
		return v, v != ""
	})
}

// Cookie binds request cookies into a struct using `cookie` struct tags.
func (b *Bind) Cookie(dst any) error {
	return bindStructFromLookup(dst, []string{"cookie"}, func(key string) (string, bool) {
		c, err := b.c.Request.Cookie(key)
		if err != nil {
			return "", false
		}
		return c.Value, true
	})
}

// Form binds URL-encoded or multipart form values into a struct using `form` / `json` struct tags.
func (b *Bind) Form(dst any) error {
	if err := b.c.Request.ParseForm(); err != nil {
		return err
	}
	return bindStructFromLookup(dst, []string{"form", "json"}, func(key string) (string, bool) {
		vals, ok := b.c.Request.Form[key]
		if !ok || len(vals) == 0 {
			return "", false
		}
		return vals[0], true
	})
}

// All binds URI -> Query -> Header -> Cookie -> Body (if present) into dst (Fiber v3 parity).
func (b *Bind) All(dst any) error {
	if err := b.URI(dst); err != nil {
		return err
	}
	if err := b.Query(dst); err != nil {
		return err
	}
	if err := b.Header(dst); err != nil {
		return err
	}
	if err := b.Cookie(dst); err != nil {
		return err
	}
	if b.c.Request.Body != nil && b.c.Request.ContentLength != 0 {
		if err := b.Body(dst); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
	}
	return nil
}

func bindStructFromLookup(dst any, tags []string, lookup func(key string) (string, bool)) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Ptr || rv.IsNil() {
		return errors.New("kilatgo: bind target must be a non-nil pointer to struct")
	}
	elem := rv.Elem()
	if elem.Kind() != reflect.Struct {
		return errors.New("kilatgo: bind target must point to a struct")
	}
	rt := elem.Type()
	for i := 0; i < rt.NumField(); i++ {
		sf := rt.Field(i)
		fv := elem.Field(i)
		if !fv.CanSet() {
			continue
		}
		key := ""
		for _, tag := range tags {
			if tv := sf.Tag.Get(tag); tv != "" && tv != "-" {
				if comma := strings.IndexByte(tv, ','); comma >= 0 {
					tv = tv[:comma]
				}
				if tv != "" {
					key = tv
					break
				}
			}
		}
		if key == "" {
			key = strings.ToLower(sf.Name)
		}
		raw, ok := lookup(key)
		if !ok {
			continue
		}
		if err := setFieldValue(fv, raw); err != nil {
			return fmt.Errorf("kilatgo: field %s: %w", sf.Name, err)
		}
	}
	return nil
}

func setFieldValue(fv reflect.Value, raw string) error {
	switch fv.Kind() {
	case reflect.String:
		fv.SetString(raw)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return err
		}
		fv.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return err
		}
		fv.SetUint(n)
	case reflect.Float32, reflect.Float64:
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return err
		}
		fv.SetFloat(f)
	case reflect.Bool:
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return err
		}
		fv.SetBool(b)
	}
	return nil
}
