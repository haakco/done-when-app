package items

import (
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"
)

const (
	maxNameBytes = 1024
	maxCodeBytes = 256
	maxTextBytes = 64 << 10
)

type textField struct {
	name     string
	value    string
	maxBytes int
}

// optionalText is a textField for a value that a request may leave out.
func optionalText(name string, value *string, maxBytes int) textField {
	return textField{name: name, value: derefString(value), maxBytes: maxBytes}
}

// validateTexts rejects text that PostgreSQL cannot store or that is longer than its field allows.
func validateTexts(fields ...textField) error {
	for _, f := range fields {
		if strings.ContainsRune(f.value, 0) || !utf8.ValidString(f.value) {
			return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid "+f.name, f.name+" contains invalid characters.")
		}
		if len(f.value) > f.maxBytes {
			return newProblem(http.StatusBadRequest, CodeInvalid, "Invalid "+f.name, fmt.Sprintf("%s must be at most %d bytes.", f.name, f.maxBytes))
		}
	}
	return nil
}

func (r CreateItemRequest) validateTexts() error {
	fields := []textField{{"name", r.Name, maxNameBytes}}
	if p := r.MeasurementProject; p != nil {
		fields = append(fields,
			textField{"measurementProject.name", p.Name, maxNameBytes},
			textField{"measurementProject.description", p.Description, maxTextBytes},
			textField{"targetCode", p.Target.TargetCode, maxCodeBytes},
			textField{"target.name", p.Target.Name, maxNameBytes},
		)
		for _, s := range p.Series {
			fields = append(fields,
				textField{"seriesCode", s.SeriesCode, maxCodeBytes},
				textField{"series.name", s.Name, maxNameBytes},
				textField{"unitSlug", s.UnitSlug, maxCodeBytes},
				textField{"unitLabel", s.UnitLabel, maxCodeBytes},
				textField{"source", s.Source, maxCodeBytes},
			)
		}
	}
	if m := r.UncertaintyModel; m != nil {
		fields = append(fields,
			textField{"uncertaintyModel.name", m.Name, maxNameBytes},
			textField{"uncertaintyModel.description", m.Description, maxTextBytes},
			textField{"note", m.Note, maxTextBytes},
		)
	}
	return validateTexts(fields...)
}

func (r UpdateSettingsRequest) validateTexts() error {
	fields := []textField{optionalText("name", r.Name, maxNameBytes)}
	if p := r.Project; p != nil {
		fields = append(fields,
			optionalText("project.name", p.Name, maxNameBytes),
			optionalText("project.description", p.Description, maxTextBytes),
			optionalText("definitionOfDone", p.DefinitionOfDone, maxTextBytes),
		)
	}
	return validateTexts(fields...)
}
