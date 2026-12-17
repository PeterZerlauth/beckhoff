package symbol

import (
	"strings"
)

// TypeRegistry resolves data type entries by name over an uploaded
// data-type table (the ADSIGRP_SYM_DT_UPLOAD 0xF00E stream). It is the
// lookup half of the typed-value codec: struct members, array elements and
// enum base types reference their inner type by name through the entry's
// TypeName field (the official resolution rule — the Node.js ads-client and
// the TwinCAT.Ads TypeSystem both recurse on that name), and the registry
// maps those names back to entries.
//
// A registry is immutable after NewTypeRegistry and safe for concurrent
// use. Lookups are case-insensitive and ignore whitespace: TwinCAT array
// declaration names vary in spacing ("ARRAY [0..1] OF X" vs "ARRAY[0..1]
// OF X") and symbol Type strings do not always match the uploaded entry
// name byte for byte.
type TypeRegistry struct {
	byName  map[string]*DataTypeEntry
	entries []*DataTypeEntry
}

// NewTypeRegistry indexes the top-level entries of a data-type table by
// EntryName. Later duplicates of a name replace earlier ones (the server
// replaces same-named types on re-upload). The zero registry is usable: it
// resolves nothing.
func NewTypeRegistry(entries []*DataTypeEntry) *TypeRegistry {
	r := &TypeRegistry{entries: entries}
	r.build()
	return r
}

func (r *TypeRegistry) build() {
	r.byName = make(map[string]*DataTypeEntry, len(r.entries))
	for _, e := range r.entries {
		if e == nil {
			continue
		}
		r.byName[normalizeTypeName(e.EntryName)] = e
	}
}

// Lookup returns the entry registered under name, reporting false when the
// name is unknown (including primitive type names like "INT", which TwinCAT
// does not list as data-type entries).
func (r *TypeRegistry) Lookup(name string) (*DataTypeEntry, bool) {
	if r == nil {
		return nil, false
	}
	e, ok := r.byName[normalizeTypeName(name)]
	return e, ok
}

// Entries returns the registered top-level entries in upload order. The
// slice aliases the registry's backing array; callers must not mutate it.
func (r *TypeRegistry) Entries() []*DataTypeEntry {
	if r == nil {
		return nil
	}
	return r.entries
}

// normalizeTypeName is the lookup key: trimmed, case-folded and with every
// whitespace character removed, so array declarations match regardless of
// spacing.
func normalizeTypeName(name string) string {
	name = strings.TrimSpace(name)
	if !strings.ContainsAny(name, " \t") {
		return strings.ToUpper(name)
	}
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			continue
		}
		b.WriteRune(r)
	}
	return strings.ToUpper(b.String())
}
