package widgets

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/0xmattg/go-press/core/widget"
)

const (
	maxTitleLen     = 255
	maxTextValueLen = 20000
	maxShortLen     = 255
	maxNumberValue  = 1000000
)

var (
	areaPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	langPattern = regexp.MustCompile(`^([a-zA-Z]{2,3}([_-][a-zA-Z0-9]{2,8})?)?$`)

	errInvalidArea     = errors.New("invalid widget area")
	errInvalidLanguage = errors.New("invalid language code")
	errTitleTooLong    = errors.New("title is too long")
	errValueTooLong    = errors.New("field value is too long")
	errInvalidNumber   = errors.New("field must be a number")
	errInvalidOption   = errors.New("field has an unknown option")
)

// fieldError ties a validation failure to the field label.
type fieldError struct {
	Field string
	Err   error
}

func (e *fieldError) Error() string { return e.Field + ": " + e.Err.Error() }
func (e *fieldError) Unwrap() error { return e.Err }

// editInput is the validated result of the widget edit form.
type editInput struct {
	Area     string
	Title    string
	Language string
	Active   bool
	Settings widget.Settings
}

func validArea(area string) bool { return areaPattern.MatchString(area) }

// parseEditForm validates the edit form against the widget type's fields.
// Only declared fields are kept, so the stored settings never grow
// arbitrary keys from a crafted request.
func parseEditForm(form url.Values, fields []widget.Field) (editInput, error) {
	in := editInput{
		Area:     strings.TrimSpace(form.Get("area")),
		Title:    strings.TrimSpace(form.Get("title")),
		Language: strings.TrimSpace(form.Get("language")),
		Active:   form.Get("active") == "1",
	}
	if !validArea(in.Area) {
		return in, errInvalidArea
	}
	if utf8.RuneCountInString(in.Title) > maxTitleLen {
		return in, errTitleTooLong
	}
	if !langPattern.MatchString(in.Language) {
		return in, errInvalidLanguage
	}
	settings, err := parseSettings(form, fields)
	if err != nil {
		return in, err
	}
	in.Settings = settings
	return in, nil
}

func parseSettings(form url.Values, fields []widget.Field) (widget.Settings, error) {
	out := widget.Settings{}
	for _, f := range fields {
		v, err := parseFieldValue(f, form)
		if err != nil {
			return nil, &fieldError{Field: f.Label, Err: err}
		}
		out[f.Name] = v
	}
	return out, nil
}

func parseFieldValue(f widget.Field, form url.Values) (string, error) {
	raw := form.Get("setting_" + f.Name)
	switch f.Kind {
	case widget.FieldCheckbox:
		if raw == "1" {
			return "1", nil
		}
		return "0", nil
	case widget.FieldNumber:
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return f.Default, nil
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > maxNumberValue {
			return "", errInvalidNumber
		}
		return strconv.Itoa(n), nil
	case widget.FieldSelect:
		return parseSelect(f, strings.TrimSpace(raw))
	case widget.FieldTextarea:
		if len(raw) > maxTextValueLen {
			return "", errValueTooLong
		}
		return raw, nil
	default:
		raw = strings.TrimSpace(raw)
		if utf8.RuneCountInString(raw) > maxShortLen {
			return "", errValueTooLong
		}
		return raw, nil
	}
}

func parseSelect(f widget.Field, raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	for _, o := range f.Options {
		if o.Value == raw {
			return raw, nil
		}
	}
	return "", errInvalidOption
}
