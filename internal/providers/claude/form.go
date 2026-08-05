package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/mail"
	"net/url"
	"sort"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/grafana/a3/internal/providers"
)

type claudeFormSchema struct {
	Schema     *string                    `json:"$schema"`
	Type       string                     `json:"type"`
	Required   []string                   `json:"required"`
	Properties map[string]json.RawMessage `json:"properties"`
}

type claudeFormProperty struct {
	Type        string                  `json:"type"`
	Title       *string                 `json:"title"`
	Description *string                 `json:"description"`
	Default     json.RawMessage         `json:"default"`
	Format      *string                 `json:"format"`
	Minimum     *float64                `json:"minimum"`
	Maximum     *float64                `json:"maximum"`
	MinLength   *uint32                 `json:"minLength"`
	MaxLength   *uint32                 `json:"maxLength"`
	MinItems    *uint64                 `json:"minItems"`
	MaxItems    *uint64                 `json:"maxItems"`
	Enum        []string                `json:"enum"`
	EnumNames   []string                `json:"enumNames"`
	OneOf       []claudeFormConstOption `json:"oneOf"`
	Items       json.RawMessage         `json:"items"`
}

type claudeFormConstOption struct {
	Const *string `json:"const"`
	Title *string `json:"title"`
}

type claudeFormField struct {
	name      string
	kind      providers.InteractionQuestionKind
	valueType string
	required  bool
	options   []string
	format    string
	minimum   *float64
	maximum   *float64
	minLength *uint32
	maxLength *uint32
	minItems  *uint64
	maxItems  *uint64
}

func parseClaudeForm(raw json.RawMessage) ([]claudeFormField, []providers.InteractionQuestion, error) {
	var schema claudeFormSchema
	if decodeClaudeStrict(raw, &schema) != nil || schema.Type != "object" || schema.Properties == nil || len(schema.Properties) == 0 {
		return nil, nil, errors.New("invalid Claude elicitation schema")
	}
	required := make(map[string]struct{}, len(schema.Required))
	for _, name := range schema.Required {
		if _, exists := schema.Properties[name]; !exists {
			return nil, nil, errors.New("Claude elicitation requires unknown property")
		}
		if _, duplicate := required[name]; duplicate {
			return nil, nil, errors.New("Claude elicitation repeats required property")
		}
		required[name] = struct{}{}
	}
	names := make([]string, 0, len(schema.Properties))
	for name := range schema.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	fields := make([]claudeFormField, 0, len(names))
	questions := make([]providers.InteractionQuestion, 0, len(names))
	seenPrompts := make(map[string]struct{}, len(names))
	for _, name := range names {
		field, question, err := parseClaudeFormProperty(name, schema.Properties[name])
		if err != nil {
			return nil, nil, err
		}
		if question.Prompt == "" {
			return nil, nil, errors.New("empty Claude elicitation prompt")
		}
		if _, duplicate := seenPrompts[question.Prompt]; duplicate {
			return nil, nil, errors.New("ambiguous Claude elicitation prompts")
		}
		seenPrompts[question.Prompt] = struct{}{}
		_, field.required = required[name]
		question.Required = field.required
		fields = append(fields, field)
		questions = append(questions, question)
	}
	return fields, questions, nil
}

func parseClaudeFormProperty(name string, raw json.RawMessage) (claudeFormField, providers.InteractionQuestion, error) {
	var schema claudeFormProperty
	if decodeClaudeStrict(raw, &schema) != nil || schema.Type == "" {
		return claudeFormField{}, providers.InteractionQuestion{}, errors.New("invalid Claude elicitation property")
	}
	var encodedFields map[string]json.RawMessage
	if json.Unmarshal(raw, &encodedFields) != nil {
		return claudeFormField{}, providers.InteractionQuestion{}, errors.New("invalid Claude elicitation property")
	}
	prompt := name
	if schema.Title != nil && *schema.Title != "" {
		prompt = *schema.Title
	}
	field := claudeFormField{
		name: name, valueType: schema.Type, minimum: schema.Minimum, maximum: schema.Maximum,
		minLength: schema.MinLength, maxLength: schema.MaxLength,
		minItems: schema.MinItems, maxItems: schema.MaxItems,
	}
	if schema.Format != nil {
		field.format = *schema.Format
	}
	question := providers.InteractionQuestion{Prompt: safeClaudeDisplay(prompt)}
	switch schema.Type {
	case "boolean":
		if !onlyClaudeJSONFields(encodedFields, "type", "title", "description", "default") || !validClaudeFormDefault(schema.Default, "boolean", nil) {
			return claudeFormField{}, providers.InteractionQuestion{}, errors.New("invalid Claude boolean property")
		}
		field.kind, question.Kind = providers.InteractionQuestionConfirm, providers.InteractionQuestionConfirm
	case "number", "integer":
		if !onlyClaudeJSONFields(encodedFields, "type", "title", "description", "default", "minimum", "maximum") || !validClaudeBounds(schema.Minimum, schema.Maximum) || !validClaudeFormDefault(schema.Default, schema.Type, nil) {
			return claudeFormField{}, providers.InteractionQuestion{}, errors.New("invalid Claude numeric property")
		}
		field.kind, question.Kind = providers.InteractionQuestionText, providers.InteractionQuestionText
	case "string":
		if field.format != "" && field.format != "email" && field.format != "uri" && field.format != "date" && field.format != "date-time" {
			return claudeFormField{}, providers.InteractionQuestion{}, errors.New("unsupported Claude string format")
		}
		hasEnum := hasClaudeJSONField(encodedFields, "enum")
		hasOneOf := hasClaudeJSONField(encodedFields, "oneOf")
		if hasEnum && hasOneOf {
			return claudeFormField{}, providers.InteractionQuestion{}, errors.New("ambiguous Claude selection property")
		}
		switch {
		case hasEnum:
			if !onlyClaudeJSONFields(encodedFields, "type", "title", "description", "default", "enum", "enumNames") || len(schema.Enum) == 0 {
				return claudeFormField{}, providers.InteractionQuestion{}, errors.New("invalid Claude enum property")
			}
		case hasOneOf:
			if !onlyClaudeJSONFields(encodedFields, "type", "title", "description", "default", "oneOf") || len(schema.OneOf) == 0 {
				return claudeFormField{}, providers.InteractionQuestion{}, errors.New("invalid Claude titled enum property")
			}
		default:
			if !onlyClaudeJSONFields(encodedFields, "type", "title", "description", "default", "format", "minLength", "maxLength") || !validClaudeLengths(schema.MinLength, schema.MaxLength) {
				return claudeFormField{}, providers.InteractionQuestion{}, errors.New("invalid Claude string property")
			}
		}
		values, options, err := claudeEnumOptions(schema.Enum, schema.EnumNames, schema.OneOf)
		if err != nil || !validClaudeFormDefault(schema.Default, "string", values) {
			return claudeFormField{}, providers.InteractionQuestion{}, errors.New("invalid Claude string options")
		}
		if len(values) == 0 {
			field.kind, question.Kind = providers.InteractionQuestionText, providers.InteractionQuestionText
		} else {
			field.kind, field.options = providers.InteractionQuestionSelect, values
			question.Kind, question.Options = providers.InteractionQuestionSelect, options
		}
	case "array":
		if !onlyClaudeJSONFields(encodedFields, "type", "title", "description", "default", "items", "minItems", "maxItems") || !validClaudeItemBounds(schema.MinItems, schema.MaxItems) {
			return claudeFormField{}, providers.InteractionQuestion{}, errors.New("invalid Claude multi-select property")
		}
		values, options, err := claudeArrayOptions(schema.Items)
		if err != nil || len(values) == 0 || !validClaudeArrayDefault(schema.Default, values) {
			return claudeFormField{}, providers.InteractionQuestion{}, errors.New("invalid Claude multi-select options")
		}
		field.kind, field.options = providers.InteractionQuestionMultiSelect, values
		question.Kind, question.Options = providers.InteractionQuestionMultiSelect, options
	default:
		return claudeFormField{}, providers.InteractionQuestion{}, errors.New("unsupported Claude elicitation property")
	}
	return field, question, nil
}

func claudeFormContent(fields []claudeFormField, normalized []providers.InteractionAnswer) (map[string]any, error) {
	answers, err := normalizedClaudeAnswers(len(fields), normalized)
	if err != nil {
		return nil, err
	}
	content := make(map[string]any, len(answers))
	for index, field := range fields {
		answer, answered := answers[index]
		if !answered {
			if field.required {
				return nil, errors.New("missing required Claude form answer")
			}
			continue
		}
		switch field.kind {
		case providers.InteractionQuestionConfirm:
			if len(answer.Values) != 1 {
				return nil, errors.New("invalid Claude form confirmation")
			}
			value, err := strconv.ParseBool(answer.Values[0])
			if err != nil {
				return nil, errors.New("invalid Claude form confirmation")
			}
			content[field.name] = value
		case providers.InteractionQuestionText:
			if len(answer.Values) != 1 {
				return nil, errors.New("invalid Claude form text answer")
			}
			value := answer.Values[0]
			if err := validateClaudeText(field, value); err != nil {
				return nil, err
			}
			switch field.valueType {
			case "integer":
				integer, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					return nil, errors.New("invalid Claude form integer")
				}
				content[field.name] = integer
			case "number":
				number, err := strconv.ParseFloat(value, 64)
				if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
					return nil, errors.New("invalid Claude form number")
				}
				content[field.name] = number
			default:
				content[field.name] = value
			}
		case providers.InteractionQuestionSelect:
			if len(answer.Options) != 1 || answer.Options[0] < 0 || answer.Options[0] >= len(field.options) {
				return nil, errors.New("invalid Claude form selection")
			}
			content[field.name] = field.options[answer.Options[0]]
		case providers.InteractionQuestionMultiSelect:
			if field.minItems != nil && uint64(len(answer.Options)) < *field.minItems {
				return nil, errors.New("Claude form selection has too few values")
			}
			if field.maxItems != nil && uint64(len(answer.Options)) > *field.maxItems {
				return nil, errors.New("Claude form selection has too many values")
			}
			values := make([]string, 0, len(answer.Options))
			seen := make(map[int]struct{}, len(answer.Options))
			for _, option := range answer.Options {
				if option < 0 || option >= len(field.options) {
					return nil, errors.New("invalid Claude form multi-selection")
				}
				if _, duplicate := seen[option]; duplicate {
					return nil, errors.New("duplicate Claude form multi-selection")
				}
				seen[option] = struct{}{}
				values = append(values, field.options[option])
			}
			content[field.name] = values
		default:
			return nil, errors.New("unsupported Claude form answer")
		}
	}
	return content, nil
}

func validateClaudeText(field claudeFormField, value string) error {
	switch field.valueType {
	case "string":
		length := uint64(utf8.RuneCountInString(value))
		if field.minLength != nil && length < uint64(*field.minLength) {
			return errors.New("Claude form text is too short")
		}
		if field.maxLength != nil && length > uint64(*field.maxLength) {
			return errors.New("Claude form text is too long")
		}
		switch field.format {
		case "":
			return nil
		case "email":
			address, err := mail.ParseAddress(value)
			if err != nil || address.Address != value {
				return errors.New("Claude form text is not an email")
			}
		case "uri":
			parsed, err := url.ParseRequestURI(value)
			if err != nil || parsed.Scheme == "" {
				return errors.New("Claude form text is not a URI")
			}
		case "date":
			if _, err := time.Parse("2006-01-02", value); err != nil {
				return errors.New("Claude form text is not a date")
			}
		case "date-time":
			if _, err := time.Parse(time.RFC3339, value); err != nil {
				return errors.New("Claude form text is not a date-time")
			}
		}
		return nil
	case "integer":
		integer, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return errors.New("Claude form answer is not an integer")
		}
		return validateClaudeNumber(field, float64(integer))
	case "number":
		number, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
			return errors.New("Claude form answer is not a number")
		}
		return validateClaudeNumber(field, number)
	default:
		return errors.New("unsupported Claude form text")
	}
}

func validateClaudeNumber(field claudeFormField, number float64) error {
	if field.minimum != nil && number < *field.minimum {
		return errors.New("Claude form number is below its minimum")
	}
	if field.maximum != nil && number > *field.maximum {
		return errors.New("Claude form number exceeds its maximum")
	}
	return nil
}

func decodeClaudeStrict(raw json.RawMessage, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("JSON value contains trailing data")
	}
	return nil
}

func onlyClaudeJSONFields(fields map[string]json.RawMessage, allowed ...string) bool {
	set := make(map[string]struct{}, len(allowed))
	for _, name := range allowed {
		set[name] = struct{}{}
	}
	for name := range fields {
		if _, ok := set[name]; !ok {
			return false
		}
	}
	return true
}

func hasClaudeJSONField(fields map[string]json.RawMessage, name string) bool {
	_, ok := fields[name]
	return ok
}

func validClaudeBounds(minimum, maximum *float64) bool {
	return minimum == nil || maximum == nil || *minimum <= *maximum
}

func validClaudeLengths(minimum, maximum *uint32) bool {
	return minimum == nil || maximum == nil || *minimum <= *maximum
}

func validClaudeItemBounds(minimum, maximum *uint64) bool {
	return minimum == nil || maximum == nil || *minimum <= *maximum
}

func validClaudeFormDefault(raw json.RawMessage, valueType string, options []string) bool {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return true
	}
	switch valueType {
	case "boolean":
		var value bool
		return json.Unmarshal(raw, &value) == nil
	case "integer":
		var value int64
		return json.Unmarshal(raw, &value) == nil
	case "number":
		var value float64
		return json.Unmarshal(raw, &value) == nil && !math.IsNaN(value) && !math.IsInf(value, 0)
	case "string":
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return false
		}
		return len(options) == 0 || containsClaudeOption(options, value)
	default:
		return false
	}
}

func validClaudeArrayDefault(raw json.RawMessage, options []string) bool {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return true
	}
	var values []string
	if json.Unmarshal(raw, &values) != nil {
		return false
	}
	for _, value := range values {
		if !containsClaudeOption(options, value) {
			return false
		}
	}
	return true
}

func containsClaudeOption(options []string, wanted string) bool {
	for _, option := range options {
		if option == wanted {
			return true
		}
	}
	return false
}

func claudeArrayOptions(raw json.RawMessage) ([]string, []providers.InteractionOption, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil, errors.New("missing Claude array items")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil, nil, errors.New("invalid Claude array items")
	}
	if hasClaudeJSONField(fields, "enum") {
		var items struct {
			Type string   `json:"type"`
			Enum []string `json:"enum"`
		}
		if decodeClaudeStrict(raw, &items) != nil || items.Type != "string" || len(items.Enum) == 0 {
			return nil, nil, errors.New("invalid Claude array enum")
		}
		return claudeEnumOptions(items.Enum, nil, nil)
	}
	var items struct {
		AnyOf []claudeFormConstOption `json:"anyOf"`
	}
	if decodeClaudeStrict(raw, &items) != nil || len(items.AnyOf) == 0 {
		return nil, nil, errors.New("invalid Claude array options")
	}
	return claudeEnumOptions(nil, nil, items.AnyOf)
}

func claudeEnumOptions(values, names []string, titled []claudeFormConstOption) ([]string, []providers.InteractionOption, error) {
	if len(titled) > 0 {
		values = make([]string, 0, len(titled))
		names = make([]string, 0, len(titled))
		for _, option := range titled {
			if option.Const == nil || option.Title == nil || *option.Const == "" || *option.Title == "" {
				return nil, nil, errors.New("invalid Claude titled option")
			}
			values = append(values, *option.Const)
			names = append(names, *option.Title)
		}
	}
	if len(values) == 0 {
		return nil, nil, nil
	}
	if len(names) != 0 && len(names) != len(values) {
		return nil, nil, errors.New("invalid Claude option labels")
	}
	seen := make(map[string]struct{}, len(values))
	seenLabels := make(map[string]struct{}, len(values))
	options := make([]providers.InteractionOption, 0, len(values))
	for index, value := range values {
		if value == "" {
			return nil, nil, errors.New("empty Claude option")
		}
		if _, duplicate := seen[value]; duplicate {
			return nil, nil, errors.New("duplicate Claude option")
		}
		seen[value] = struct{}{}
		label := value
		if len(names) != 0 {
			label = names[index]
		}
		label = safeClaudeDisplay(label)
		if label == "" {
			return nil, nil, errors.New("empty Claude option label")
		}
		if _, duplicate := seenLabels[label]; duplicate {
			return nil, nil, errors.New("ambiguous Claude option labels")
		}
		seenLabels[label] = struct{}{}
		options = append(options, providers.InteractionOption{Label: label})
	}
	return values, options, nil
}
