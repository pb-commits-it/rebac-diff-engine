// Package tuple implements canonical Zanzibar relationship tuples, strict
// validation, and subject-first chain shorthand parsing.
package tuple

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// MaxIdentLen is the maximum byte length of a type or relation identifier.
	MaxIdentLen = 256
	// MaxIDLen is the maximum byte length of an object or subject identifier.
	MaxIDLen = 512
)

var (
	// ErrInvalidTuple indicates a syntactically or structurally invalid tuple or reference.
	ErrInvalidTuple = errors.New("invalid tuple")
)

// ObjectRef identifies a concrete authorization object (type:id).
type ObjectRef struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// String formats ObjectRef canonically as "type:id".
func (o ObjectRef) String() string {
	return o.Type + ":" + o.ID
}

// Validate checks strict identifier and object ID constraints.
func (o ObjectRef) Validate() error {
	if err := ValidateIdent("object type", o.Type); err != nil {
		return err
	}
	if o.ID == "*" {
		return fmt.Errorf("%w: wildcard '*' is not permitted as object id", ErrInvalidTuple)
	}
	return ValidateID("object id", o.ID)
}

// SubjectRef identifies a direct subject (type:id), wildcard (type:*), or userset (type:id#relation).
type SubjectRef struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Relation string `json:"relation,omitempty"`
}

// IsWildcard reports whether the subject is a typed public wildcard (type:*).
func (s SubjectRef) IsWildcard() bool {
	return s.ID == "*"
}

// IsUserset reports whether the subject references a userset (type:id#relation).
func (s SubjectRef) IsUserset() bool {
	return s.Relation != ""
}

// Object returns the underlying ObjectRef for non-wildcard subjects.
func (s SubjectRef) Object() ObjectRef {
	return ObjectRef{Type: s.Type, ID: s.ID}
}

// String formats SubjectRef canonically as "type:id" or "type:id#relation".
func (s SubjectRef) String() string {
	if s.Relation != "" {
		return s.Type + ":" + s.ID + "#" + s.Relation
	}
	return s.Type + ":" + s.ID
}

// Validate checks strict subject type, ID, wildcard, and optional userset relation constraints.
func (s SubjectRef) Validate() error {
	if err := ValidateIdent("subject type", s.Type); err != nil {
		return err
	}
	if s.ID == "*" {
		if s.Relation != "" {
			return fmt.Errorf("%w: wildcard subject cannot specify relation %q", ErrInvalidTuple, s.Relation)
		}
		return nil
	}
	if err := ValidateID("subject id", s.ID); err != nil {
		return err
	}
	if s.Relation != "" {
		if err := ValidateIdent("subject relation", s.Relation); err != nil {
			return err
		}
	}
	return nil
}

// Tuple represents a canonical Zanzibar relationship tuple: object#relation@subject.
type Tuple struct {
	Object   ObjectRef  `json:"object"`
	Relation string     `json:"relation"`
	Subject  SubjectRef `json:"subject"`
}

// String formats Tuple canonically as "object_type:object_id#relation@subject_type:subject_id[#subject_relation]".
func (t Tuple) String() string {
	return t.Object.String() + "#" + t.Relation + "@" + t.Subject.String()
}

// Validate checks every component of the tuple for strict injective formatting.
func (t Tuple) Validate() error {
	if err := t.Object.Validate(); err != nil {
		return err
	}
	if err := ValidateIdent("relation", t.Relation); err != nil {
		return err
	}
	return t.Subject.Validate()
}

// Equal reports exact structural equality between two tuples.
func (t Tuple) Equal(other Tuple) bool {
	return t.Object == other.Object && t.Relation == other.Relation && t.Subject == other.Subject
}

// Compare orders two tuples deterministically for sorting and reproducible outputs.
func Compare(a, b Tuple) int {
	if c := strings.Compare(a.Object.Type, b.Object.Type); c != 0 {
		return c
	}
	if c := strings.Compare(a.Object.ID, b.Object.ID); c != 0 {
		return c
	}
	if c := strings.Compare(a.Relation, b.Relation); c != 0 {
		return c
	}
	if c := strings.Compare(a.Subject.Type, b.Subject.Type); c != 0 {
		return c
	}
	if c := strings.Compare(a.Subject.ID, b.Subject.ID); c != 0 {
		return c
	}
	return strings.Compare(a.Subject.Relation, b.Subject.Relation)
}

// ValidateIdent validates a schema/tuple type or relation name: [a-z][a-z0-9_]{0,255}.
func ValidateIdent(label, s string) error {
	if len(s) == 0 || len(s) > MaxIdentLen {
		return fmt.Errorf("%w: %s length %d out of range [1, %d]", ErrInvalidTuple, label, len(s), MaxIdentLen)
	}
	if s[0] < 'a' || s[0] > 'z' {
		return fmt.Errorf("%w: %s %q must start with lowercase ASCII letter", ErrInvalidTuple, label, s)
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return fmt.Errorf("%w: %s %q contains invalid byte 0x%02x", ErrInvalidTuple, label, s, c)
		}
	}
	return nil
}

// ValidateID validates an object or concrete subject ID (valid UTF-8, injective under '#', '@', whitespace, control chars).
func ValidateID(label, s string) error {
	if len(s) == 0 || len(s) > MaxIDLen {
		return fmt.Errorf("%w: %s length %d out of range [1, %d]", ErrInvalidTuple, label, len(s), MaxIDLen)
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("%w: %s is not valid UTF-8", ErrInvalidTuple, label)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c == 0x7f || c == '#' || c == '@' {
			return fmt.Errorf("%w: %s contains disallowed byte 0x%02x", ErrInvalidTuple, label, c)
		}
	}
	return nil
}

// ParseObject parses "type:id" into a validated ObjectRef.
func ParseObject(s string) (ObjectRef, error) {
	idx := strings.IndexByte(s, ':')
	if idx <= 0 || idx == len(s)-1 {
		return ObjectRef{}, fmt.Errorf("%w: object %q must have form type:id", ErrInvalidTuple, s)
	}
	ref := ObjectRef{Type: s[:idx], ID: s[idx+1:]}
	if err := ref.Validate(); err != nil {
		return ObjectRef{}, err
	}
	return ref, nil
}

// ParseSubject parses "type:id", "type:*", or "type:id#relation" into a validated SubjectRef.
func ParseSubject(s string) (SubjectRef, error) {
	var rel string
	mainPart := s
	if hashIdx := strings.IndexByte(s, '#'); hashIdx >= 0 {
		if strings.IndexByte(s[hashIdx+1:], '#') >= 0 {
			return SubjectRef{}, fmt.Errorf("%w: subject %q contains multiple '#' delimiters", ErrInvalidTuple, s)
		}
		mainPart = s[:hashIdx]
		rel = s[hashIdx+1:]
		if rel == "" {
			return SubjectRef{}, fmt.Errorf("%w: subject %q has empty relation after '#'", ErrInvalidTuple, s)
		}
	}
	colonIdx := strings.IndexByte(mainPart, ':')
	if colonIdx <= 0 || colonIdx == len(mainPart)-1 {
		return SubjectRef{}, fmt.Errorf("%w: subject %q must have form type:id[#relation]", ErrInvalidTuple, s)
	}
	ref := SubjectRef{
		Type:     mainPart[:colonIdx],
		ID:       mainPart[colonIdx+1:],
		Relation: rel,
	}
	if err := ref.Validate(); err != nil {
		return SubjectRef{}, err
	}
	return ref, nil
}

// Parse parses a strict canonical single-'@' Zanzibar tuple: object#relation@subject.
func Parse(s string) (Tuple, error) {
	atIdx := strings.IndexByte(s, '@')
	if atIdx <= 0 || atIdx == len(s)-1 {
		return Tuple{}, fmt.Errorf("%w: tuple %q must contain '@' separating object#relation and subject", ErrInvalidTuple, s)
	}
	if strings.IndexByte(s[atIdx+1:], '@') >= 0 {
		return Tuple{}, fmt.Errorf("%w: tuple %q contains multiple '@' delimiters (use ParseChain for chains)", ErrInvalidTuple, s)
	}
	lhs := s[:atIdx]
	rhs := s[atIdx+1:]

	hashIdx := strings.IndexByte(lhs, '#')
	if hashIdx <= 0 || hashIdx == len(lhs)-1 {
		return Tuple{}, fmt.Errorf("%w: object side %q must have form type:id#relation", ErrInvalidTuple, lhs)
	}
	if strings.IndexByte(lhs[hashIdx+1:], '#') >= 0 {
		return Tuple{}, fmt.Errorf("%w: object side %q contains multiple '#' delimiters", ErrInvalidTuple, lhs)
	}

	obj, err := ParseObject(lhs[:hashIdx])
	if err != nil {
		return Tuple{}, err
	}
	rel := lhs[hashIdx+1:]
	subj, err := ParseSubject(rhs)
	if err != nil {
		return Tuple{}, err
	}
	t := Tuple{Object: obj, Relation: rel, Subject: subj}
	if err := t.Validate(); err != nil {
		return Tuple{}, err
	}
	return t, nil
}

// ParseChain parses either a canonical single-'@' tuple (object#relation@subject)
// or a subject-first multi-'@' relationship chain such as:
//
//	user:alice#member@group:eng#viewer@doc:1
//
// which expands into canonical tuples:
//
//	[group:eng#member@user:alice, doc:1#viewer@group:eng#member]
func ParseChain(s string) ([]Tuple, error) {
	parts := strings.Split(s, "@")
	if len(parts) < 2 {
		return nil, fmt.Errorf("%w: chain %q must contain at least one '@'", ErrInvalidTuple, s)
	}
	if len(parts) == 2 {
		t, err := Parse(s)
		if err != nil {
			return nil, err
		}
		return []Tuple{t}, nil
	}

	// Subject-first chain: seg[0]@seg[1]@...@seg[n-1]
	// Every seg[i] for i < n-1 has form "<entity>#<outgoing_rel>",
	// and seg[n-1] has form "<terminal_object>" (no '#').
	if strings.ContainsRune(parts[len(parts)-1], '#') {
		return nil, fmt.Errorf("%w: terminal chain target %q must not include '#relation'", ErrInvalidTuple, parts[len(parts)-1])
	}

	type hopSeg struct {
		entity string
		outRel string
	}
	segs := make([]hopSeg, len(parts))
	for i := 0; i < len(parts)-1; i++ {
		hashIdx := strings.IndexByte(parts[i], '#')
		if hashIdx <= 0 || hashIdx == len(parts[i])-1 {
			return nil, fmt.Errorf("%w: chain segment %d (%q) must have form type:id#relation", ErrInvalidTuple, i, parts[i])
		}
		if strings.IndexByte(parts[i][hashIdx+1:], '#') >= 0 {
			return nil, fmt.Errorf("%w: chain segment %d (%q) contains multiple '#' delimiters", ErrInvalidTuple, i, parts[i])
		}
		segs[i] = hopSeg{
			entity: parts[i][:hashIdx],
			outRel: parts[i][hashIdx+1:],
		}
	}
	segs[len(parts)-1] = hopSeg{entity: parts[len(parts)-1]}

	tuples := make([]Tuple, 0, len(parts)-1)
	for i := 0; i < len(parts)-1; i++ {
		obj, err := ParseObject(segs[i+1].entity)
		if err != nil {
			return nil, fmt.Errorf("chain hop %d object: %w", i, err)
		}
		var subj SubjectRef
		if i == 0 {
			subj, err = ParseSubject(segs[0].entity)
			if err != nil {
				return nil, fmt.Errorf("chain hop %d subject: %w", i, err)
			}
		} else {
			prevObj, err := ParseObject(segs[i].entity)
			if err != nil {
				return nil, fmt.Errorf("chain hop %d userset subject: %w", i, err)
			}
			subj = SubjectRef{
				Type:     prevObj.Type,
				ID:       prevObj.ID,
				Relation: segs[i-1].outRel,
			}
		}
		t := Tuple{
			Object:   obj,
			Relation: segs[i].outRel,
			Subject:  subj,
		}
		if err := t.Validate(); err != nil {
			return nil, fmt.Errorf("chain hop %d: %w", i, err)
		}
		tuples = append(tuples, t)
	}
	return tuples, nil
}
