package cursorsdk

import (
	"slices"
	"sort"
	"strings"
)

// A model value is the SDK's ModelSelection in one string, the way Cursor's
// CLI writes it: the model ID, then its parameters in brackets, such as
// "claude-opus-5-5[context=300k,effort=medium]".

// ParseModel reads a model value. Empty selects the account's default.
func ParseModel(value string) *modelSelection {
	value = strings.TrimSpace(value)
	if value == "" {
		return &modelSelection{ID: "default"}
	}
	id, rest, found := strings.Cut(value, "[")
	selection := &modelSelection{ID: id}
	params, closed := strings.CutSuffix(rest, "]")
	if !found || !closed {
		return &modelSelection{ID: value}
	}
	for _, pair := range strings.Split(params, ",") {
		key, val, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if ok && key != "" {
			selection.Params = append(selection.Params, modelParameter{ID: key, Value: val})
		}
	}
	return selection
}

// FormatModel writes a model value. The parameters are sorted, so one
// selection has one value.
func FormatModel(id string, params []modelParameter) string {
	if len(params) == 0 {
		return id
	}
	pairs := make([]string, 0, len(params))
	for _, param := range params {
		pairs = append(pairs, param.ID+"="+param.Value)
	}
	sort.Strings(pairs)
	return id + "[" + strings.Join(pairs, ",") + "]"
}

// effortParams are the parameter IDs that hold a model's effort, in the
// order a model with several takes them.
var effortParams = []string{"effort", "reasoning", "thinking"}

// fastParam doubles a model's speed at a higher price; a choice keeps it off
// until the user turns it on.
const fastParam = "fast"

// modelChoices lists one choice per model. Cursor names each combination of
// a model's parameters as its own variant, such as "Opus 5.5 1M High"; the
// choice keeps the model once, with its parameters, and selects the default
// variant.
func modelChoices(models []model) []Model {
	choices := make([]Model, 0, len(models))
	ids := make([]string, 0, len(models))
	seen := map[string]bool{}
	for _, entry := range models {
		if entry.ID == "" || seen[entry.ID] {
			continue
		}
		seen[entry.ID] = true
		name := entry.DisplayName
		if name == "" {
			name = entry.ID
		}
		params := modelParams(entry)
		defaults := make([]modelParameter, 0, len(params))
		for _, param := range params {
			defaults = append(defaults, modelParameter{ID: param.ID, Value: param.Default})
		}
		choices = append(choices, Model{ID: FormatModel(entry.ID, defaults), Name: name, Params: params})
		ids = append(ids, entry.ID)
	}
	nameApart(choices, ids)
	return choices
}

// nameApart adds the model ID to the names that two or more models share,
// such as two "Auto" models, so a picker can tell them apart.
// ids[i] is the catalog ID of choices[i].
func nameApart(choices []Model, ids []string) {
	count := map[string]int{}
	for _, choice := range choices {
		count[choice.Name]++
	}
	for i := range choices {
		if count[choices[i].Name] > 1 && ids[i] != choices[i].Name {
			choices[i].Name = choices[i].Name + " (" + ids[i] + ")"
		}
	}
}

// modelParams reads a model's parameters from its definitions, or, for a
// catalog that has none, from its variants. The effort comes first.
func modelParams(entry model) []ModelParam {
	var params []ModelParam
	index := map[string]int{}
	add := func(id, name, value, valueName string) {
		if id == "" || value == "" {
			return
		}
		at, ok := index[id]
		if !ok {
			if name == "" {
				name = titleWords(id)
			}
			at = len(params)
			index[id] = at
			params = append(params, ModelParam{ID: id, Name: name})
		}
		for _, existing := range params[at].Values {
			if existing.ID == value {
				return
			}
		}
		if valueName == "" {
			valueName = valueLabel(value)
		}
		params[at].Values = append(params[at].Values, ModelParamValue{ID: value, Name: valueName})
	}
	for _, definition := range entry.Parameters {
		for _, value := range definition.Values {
			add(strings.TrimSpace(definition.ID), strings.TrimSpace(definition.DisplayName),
				strings.TrimSpace(value.Value), strings.TrimSpace(value.DisplayName))
		}
	}
	if len(params) == 0 {
		for _, variant := range entry.Variants {
			for _, param := range variant.Params {
				add(strings.TrimSpace(param.ID), "", strings.TrimSpace(param.Value), "")
			}
		}
	}
	defaults := defaultVariantParams(entry.Variants)
	for i := range params {
		param := &params[i]
		param.Default = param.Values[0].ID
		if value, ok := defaults[param.ID]; ok && param.has(value) {
			param.Default = value
		}
		if param.ID == fastParam && param.has("false") {
			param.Default = "false"
		}
	}
	for _, id := range effortParams {
		at, ok := index[id]
		if !ok || params[at].boolean() {
			continue
		}
		effort := params[at]
		effort.Effort = true
		return append([]ModelParam{effort}, slices.Delete(params, at, at+1)...)
	}
	return params
}

// defaultVariantParams returns the parameters of the variant Cursor marks as
// the default, or of the first variant.
func defaultVariantParams(variants []modelVariant) map[string]string {
	if len(variants) == 0 {
		return nil
	}
	chosen := variants[0]
	for _, variant := range variants {
		if variant.IsDefault {
			chosen = variant
			break
		}
	}
	values := make(map[string]string, len(chosen.Params))
	for _, param := range chosen.Params {
		values[strings.TrimSpace(param.ID)] = strings.TrimSpace(param.Value)
	}
	return values
}

func (p ModelParam) has(value string) bool {
	for _, candidate := range p.Values {
		if candidate.ID == value {
			return true
		}
	}
	return false
}

// boolean reports a parameter that is on or off, such as Fast.
func (p ModelParam) boolean() bool {
	return len(p.Values) == 2 && p.has("true") && p.has("false")
}

// titleWords names a parameter that Cursor gives no name, such as "context".
func titleWords(id string) string {
	words := strings.FieldsFunc(id, func(r rune) bool { return r == '_' || r == '-' || r == ' ' })
	for i, word := range words {
		words[i] = strings.ToUpper(word[:1]) + word[1:]
	}
	return strings.Join(words, " ")
}

// valueLabel names a value that Cursor gives no name: "1m" reads "1M" and
// "speed" reads "Speed".
func valueLabel(value string) string {
	if size := strings.TrimRight(value, "km"); size != value && size != "" && strings.Trim(size, "0123456789.") == "" {
		return strings.ToUpper(value)
	}
	return strings.ToUpper(value[:1]) + value[1:]
}
