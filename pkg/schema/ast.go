// Package schema defines the Zanzibar authorization schema AST, DSL parser,
// JSON IR codec, and fail-closed stratification and type validator.
package schema

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/tuple"
)

const (
	// MaxInputBytes is the hard size cap for schema DSL or JSON inputs (4 MiB).
	MaxInputBytes = 4 << 20
	// MaxTypes is the maximum number of object types permitted in a single schema.
	MaxTypes = 1024
	// MaxASTDepth is the maximum rewrite expression nesting depth permitted.
	MaxASTDepth = 64
	// MaxASTNodes is the maximum number of AST nodes permitted in a single permission expression.
	MaxASTNodes = 4096
)

var (
	// ErrInputTooLarge indicates input exceeded MaxInputBytes.
	ErrInputTooLarge = errors.New("schema input exceeds maximum size")
	// ErrMaxASTDepth indicates a rewrite expression exceeded MaxASTDepth.
	ErrMaxASTDepth = errors.New("rewrite expression exceeds maximum nesting depth")
	// ErrSyntax indicates a lexical or grammatical error in the schema DSL.
	ErrSyntax = errors.New("schema syntax error")
	// ErrDuplicateName indicates a duplicate type, relation, or permission name.
	ErrDuplicateName = errors.New("duplicate schema identifier")
	// ErrUnknownReference indicates a reference to an undefined type, relation, or permission.
	ErrUnknownReference = errors.New("unknown schema reference")
	// ErrNegativeCycle indicates a non-stratified negative dependency cycle through exclusion.
	ErrNegativeCycle = errors.New("non-stratified negative dependency cycle")
	// ErrInvalidTupleset indicates an invalid arrow LHS tupleset (permission, wildcard, or userset).
	ErrInvalidTupleset = errors.New("invalid arrow tupleset relation")
)

// Span records 1-indexed source coordinates for diagnostics and SARIF locations.
type Span struct {
	Line int `json:"line,omitempty"`
	Col  int `json:"col,omitempty"`
}

// NodeRef uniquely identifies a relation or permission on a type.
type NodeRef struct {
	Type string
	Name string
}

// String formats NodeRef as "type#name".
func (n NodeRef) String() string {
	return n.Type + "#" + n.Name
}

// SubjectTypeRef constrains allowed subjects on a relation: "type", "type:*", or "type#rel".
type SubjectTypeRef struct {
	Type     string `json:"type"`
	Relation string `json:"relation,omitempty"`
	Wildcard bool   `json:"wildcard,omitempty"`
	Span     Span   `json:"span,omitempty"`
}

// String formats SubjectTypeRef in DSL notation.
func (r SubjectTypeRef) String() string {
	if r.Wildcard {
		return r.Type + ":*"
	}
	if r.Relation != "" {
		return r.Type + "#" + r.Relation
	}
	return r.Type
}

// Matches reports whether concrete, wildcard, or userset subject s conforms to r.
func (r SubjectTypeRef) Matches(s tuple.SubjectRef) bool {
	if r.Type != s.Type {
		return false
	}
	if r.Wildcard {
		return s.IsWildcard()
	}
	if r.Relation != "" {
		return !s.IsWildcard() && s.Relation == r.Relation
	}
	return !s.IsWildcard() && s.Relation == ""
}

// RewriteKind enumerates Zanzibar userset rewrite AST node kinds.
type RewriteKind string

const (
	RewriteDirect       RewriteKind = "direct"
	RewriteUnion        RewriteKind = "union"
	RewriteIntersection RewriteKind = "intersection"
	RewriteExclusion    RewriteKind = "exclusion"
	RewriteArrow        RewriteKind = "arrow"
)

// RewriteExpr is a Zanzibar userset rewrite expression node.
type RewriteExpr struct {
	Kind     RewriteKind  `json:"kind"`
	Relation string       `json:"relation,omitempty"`
	Tupleset string       `json:"tupleset,omitempty"`
	Computed string       `json:"computed,omitempty"`
	Left     *RewriteExpr `json:"left,omitempty"`
	Right    *RewriteExpr `json:"right,omitempty"`
	Span     Span         `json:"span,omitempty"`
}

// String returns a canonical unambiguous DSL string for the rewrite expression.
func (e *RewriteExpr) String() string {
	if e == nil {
		return ""
	}
	switch e.Kind {
	case RewriteDirect:
		return e.Relation
	case RewriteArrow:
		return e.Tupleset + "->" + e.Computed
	case RewriteUnion:
		return "(" + e.Left.String() + " | " + e.Right.String() + ")"
	case RewriteIntersection:
		return "(" + e.Left.String() + " & " + e.Right.String() + ")"
	case RewriteExclusion:
		return "(" + e.Left.String() + " - " + e.Right.String() + ")"
	default:
		return "<unknown>"
	}
}

// Clone deep-copies a RewriteExpr tree.
func (e *RewriteExpr) Clone() *RewriteExpr {
	if e == nil {
		return nil
	}
	cp := *e
	cp.Left = e.Left.Clone()
	cp.Right = e.Right.Clone()
	return &cp
}

// RelationDef declares a stored relation with typed subject constraints.
type RelationDef struct {
	Name         string           `json:"name"`
	SubjectTypes []SubjectTypeRef `json:"subject_types"`
	Span         Span             `json:"span,omitempty"`
}

// AllowsSubject reports whether any SubjectTypeRef on the relation accepts s.
func (r *RelationDef) AllowsSubject(s tuple.SubjectRef) bool {
	if r == nil {
		return false
	}
	for _, st := range r.SubjectTypes {
		if st.Matches(s) {
			return true
		}
	}
	return false
}

// AllowsWildcardType reports whether the relation permits wildcard tuples for subjectType.
func (r *RelationDef) AllowsWildcardType(subjectType string) bool {
	if r == nil {
		return false
	}
	for _, st := range r.SubjectTypes {
		if st.Wildcard && st.Type == subjectType {
			return true
		}
	}
	return false
}

// AllowsDirectType reports whether the relation permits concrete subjects of subjectType.
func (r *RelationDef) AllowsDirectType(subjectType string) bool {
	if r == nil {
		return false
	}
	for _, st := range r.SubjectTypes {
		if !st.Wildcard && st.Relation == "" && st.Type == subjectType {
			return true
		}
	}
	return false
}

// AllowsUserset reports whether the relation permits userset subjects targetType#targetRel.
func (r *RelationDef) AllowsUserset(targetType, targetRel string) bool {
	if r == nil {
		return false
	}
	for _, st := range r.SubjectTypes {
		if !st.Wildcard && st.Type == targetType && st.Relation == targetRel {
			return true
		}
	}
	return false
}

// PermissionDef declares a computed userset permission via a rewrite expression.
type PermissionDef struct {
	Name string       `json:"name"`
	Expr *RewriteExpr `json:"expr"`
	Span Span         `json:"span,omitempty"`
}

// TypeDef declares an authorization object namespace with relations and permissions.
type TypeDef struct {
	Name        string           `json:"name"`
	Relations   []*RelationDef   `json:"relations,omitempty"`
	Permissions []*PermissionDef `json:"permissions,omitempty"`
	Span        Span             `json:"span,omitempty"`

	relByName  map[string]*RelationDef
	permByName map[string]*PermissionDef
}

// Relation looks up a declared relation on the type.
func (td *TypeDef) Relation(name string) *RelationDef {
	if td == nil {
		return nil
	}
	if td.relByName != nil {
		return td.relByName[name]
	}
	for _, r := range td.Relations {
		if r.Name == name {
			return r
		}
	}
	return nil
}

// Permission looks up a declared permission on the type.
func (td *TypeDef) Permission(name string) *PermissionDef {
	if td == nil {
		return nil
	}
	if td.permByName != nil {
		return td.permByName[name]
	}
	for _, p := range td.Permissions {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// HasMember reports whether name is either a relation or permission on td.
func (td *TypeDef) HasMember(name string) bool {
	return td.Relation(name) != nil || td.Permission(name) != nil
}

// DeadArrowWarning records a tupleToUserset expression whose tupleset targets never define Computed.
type DeadArrowWarning struct {
	Type       string `json:"type"`
	Permission string `json:"permission"`
	Tupleset   string `json:"tupleset"`
	Computed   string `json:"computed"`
	Span       Span   `json:"span,omitempty"`
}

// Schema is a validated, compiled Zanzibar authorization schema.
type Schema struct {
	Types []*TypeDef `json:"types"`

	typeByName      map[string]*TypeDef
	strata          map[NodeRef]int
	maxStratum      int
	cyclicNodes     map[NodeRef]bool
	deadArrows      []DeadArrowWarning
	leopardEligible map[NodeRef]bool
}

// Type returns the TypeDef with the given name, or nil if absent.
func (s *Schema) Type(name string) *TypeDef {
	if s == nil {
		return nil
	}
	if s.typeByName != nil {
		return s.typeByName[name]
	}
	for _, td := range s.Types {
		if td.Name == name {
			return td
		}
	}
	return nil
}

// Strata returns a copy of the topological stratification map (0..MaxStratum).
func (s *Schema) Strata() map[NodeRef]int {
	out := make(map[NodeRef]int, len(s.strata))
	for k, v := range s.strata {
		out[k] = v
	}
	return out
}

// MaxStratum returns the highest negation stratum index in the schema.
func (s *Schema) MaxStratum() int {
	return s.maxStratum
}

// CyclicNodes returns a copy of the map of nodes participating in positive recursion cycles.
func (s *Schema) CyclicNodes() map[NodeRef]bool {
	out := make(map[NodeRef]bool, len(s.cyclicNodes))
	for k, v := range s.cyclicNodes {
		out[k] = v
	}
	return out
}

// DeadArrows returns a copy of all dead tupleToUserset arrows discovered during validation.
func (s *Schema) DeadArrows() []DeadArrowWarning {
	out := make([]DeadArrowWarning, len(s.deadArrows))
	copy(out, s.deadArrows)
	return out
}

// LeopardEligible returns a copy of the map of nodes whose entire transitive dependency cone
// uses only direct relations and unions (zero intersections, exclusions, or arrows).
func (s *Schema) LeopardEligible() map[NodeRef]bool {
	out := make(map[NodeRef]bool, len(s.leopardEligible))
	for k, v := range s.leopardEligible {
		out[k] = v
	}
	return out
}

// IsLeopardEligible reports whether the given (type, member) node is Leopard-eligible.
func (s *Schema) IsLeopardEligible(typeName, member string) bool {
	if s == nil {
		return false
	}
	return s.leopardEligible[NodeRef{Type: typeName, Name: member}]
}

// Format renders the schema into canonical, deterministic DSL syntax.
func (s *Schema) Format() string {
	var b strings.Builder
	for i, td := range s.Types {
		if i > 0 {
			b.WriteByte('\n')
		}
		if len(td.Relations) == 0 && len(td.Permissions) == 0 {
			fmt.Fprintf(&b, "type %s {}\n", td.Name)
			continue
		}
		fmt.Fprintf(&b, "type %s {\n", td.Name)
		for _, r := range td.Relations {
			parts := make([]string, len(r.SubjectTypes))
			for j, st := range r.SubjectTypes {
				parts[j] = st.String()
			}
			fmt.Fprintf(&b, "  relation %s: %s\n", r.Name, strings.Join(parts, " | "))
		}
		if len(td.Relations) > 0 && len(td.Permissions) > 0 {
			b.WriteByte('\n')
		}
		for _, p := range td.Permissions {
			fmt.Fprintf(&b, "  permission %s = %s\n", p.Name, p.Expr.String())
		}
		b.WriteString("}\n")
	}
	return b.String()
}

// ParseJSON unmarshals a JSON IR schema and runs full fail-closed validation.
func ParseJSON(data []byte) (*Schema, error) {
	if len(data) > MaxInputBytes {
		return nil, fmt.Errorf("%w: %d bytes > %d", ErrInputTooLarge, len(data), MaxInputBytes)
	}
	var s Schema
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSyntax, err)
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &s, nil
}
