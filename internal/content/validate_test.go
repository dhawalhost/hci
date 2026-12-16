package content

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestValidateDocument(t *testing.T) {
	lim := DefaultLimits()
	if err := ValidateDocument(sampleDoc(), lim); err != nil {
		t.Fatalf("sample must be valid: %v", err)
	}
	deep := func(n int) []Block {
		b := Block{ID: fmt.Sprint("d", n), Type: "p"}
		for i := n - 1; i >= 1; i-- {
			b = Block{ID: fmt.Sprint("d", i), Type: "p", Children: []Block{b}}
		}
		return []Block{b}
	}
	many := make([]Block, lim.MaxBlocks+1)
	for i := range many {
		many[i] = Block{ID: fmt.Sprint("m", i), Type: "p"}
	}
	cases := map[string]struct {
		mut func(*CanonicalDocument)
		is  error // sentinel, or nil => ValidationError
	}{
		"unsupported schema": {func(d *CanonicalDocument) { d.SchemaVersion = 2 }, ErrSchemaUnsupported},
		"zero schema":        {func(d *CanonicalDocument) { d.SchemaVersion = 0 }, ErrSchemaUnsupported},
		"duplicate block id": {func(d *CanonicalDocument) { d.Blocks[1].ID = "b1" }, nil},
		"dup id in child":    {func(d *CanonicalDocument) { d.Blocks[1].Children[0].ID = "b2" }, nil},
		"empty block id":     {func(d *CanonicalDocument) { d.Blocks[0].ID = "" }, nil},
		"empty block type":   {func(d *CanonicalDocument) { d.Blocks[0].Type = "" }, nil},
		"too deep":           {func(d *CanonicalDocument) { d.Blocks = deep(lim.MaxDepth + 1) }, nil},
		"too many blocks":    {func(d *CanonicalDocument) { d.Blocks = many }, nil},
		"attrs not object":   {func(d *CanonicalDocument) { d.Blocks[0].Attributes = json.RawMessage(`[1]`) }, nil},
		"attrs too big": {func(d *CanonicalDocument) {
			d.Blocks[0].Attributes = json.RawMessage(`{"a":"` + strings.Repeat("x", lim.MaxAttributeBytes) + `"}`)
		}, nil},
		"ext no namespace": {func(d *CanonicalDocument) { d.Extensions[0].Namespace = "" }, nil},
		"ext bad payload":  {func(d *CanonicalDocument) { d.Extensions[0].Payload = json.RawMessage(`{`) }, nil},
		"ext payload big": {func(d *CanonicalDocument) {
			d.Extensions[0].Payload = json.RawMessage(`"` + strings.Repeat("x", lim.MaxExtensionBytes) + `"`)
		}, nil},
		"bad doc slug": {func(d *CanonicalDocument) { d.Metadata.Slug = "Bad Slug" }, nil},
		"long title":   {func(d *CanonicalDocument) { d.Metadata.Title = strings.Repeat("t", lim.MaxTitleRunes+1) }, nil},
		"empty tag":    {func(d *CanonicalDocument) { d.Metadata.Tags = []string{""} }, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			d := sampleDoc()
			c.mut(&d)
			err := ValidateDocument(d, lim)
			if err == nil {
				t.Fatal("expected error")
			}
			var ve *ValidationError
			if c.is != nil && !errors.Is(err, c.is) {
				t.Fatalf("want %v got %v", c.is, err)
			}
			if c.is == nil && !errors.As(err, &ve) {
				t.Fatalf("want ValidationError got %T %v", err, err)
			}
		})
	}
}

func TestValidateParentsGraphRules(t *testing.T) {
	a, b := "A", "B"
	ok := []struct {
		k  RevisionKind
		ps []string
	}{{KindInitial, nil}, {KindNormal, []string{a}}, {KindMerge, []string{a, b}}}
	for _, c := range ok {
		if err := ValidateParents(c.k, c.ps); err != nil {
			t.Errorf("kind %d %v: %v", c.k, c.ps, err)
		}
	}
	bad := []struct {
		k  RevisionKind
		ps []string
	}{
		{KindInitial, []string{a}}, {KindNormal, nil}, {KindNormal, []string{a, b}},
		{KindMerge, []string{a}}, {KindMerge, nil}, {KindMerge, []string{a, a}}, {KindNormal, []string{a, a}},
	}
	for _, c := range bad {
		if err := ValidateParents(c.k, c.ps); !errors.Is(err, ErrParentInvalid) {
			t.Errorf("kind %d %v: want ErrParentInvalid, got %v", c.k, c.ps, err)
		}
	}
}
