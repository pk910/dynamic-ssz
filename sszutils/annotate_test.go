// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package sszutils

import (
	"reflect"
	"strings"
	"sync"
	"testing"
)

type testAnnotatedList []uint32

type testAnnotatedList2 []uint64

func TestAnnotate_BasicRegistration(t *testing.T) {
	Annotate[testAnnotatedList](`ssz-max:"20"`)

	tag, ok := LookupAnnotation(reflect.TypeFor[testAnnotatedList]())
	if !ok {
		t.Fatal("expected annotation to be found")
	}

	if tag != `ssz-max:"20"` {
		t.Fatalf("expected tag %q, got %q", `ssz-max:"20"`, tag)
	}
}

func TestAnnotate_MultipleTags(t *testing.T) {
	Annotate[testAnnotatedList2](`ssz-max:"4096" dynssz-max:"MAX_BLOBS"`)

	tag, ok := LookupAnnotation(reflect.TypeFor[testAnnotatedList2]())
	if !ok {
		t.Fatal("expected annotation to be found")
	}

	if tag != `ssz-max:"4096" dynssz-max:"MAX_BLOBS"` {
		t.Fatalf("unexpected tag: %q", tag)
	}
}

func TestAnnotate_LookupMiss(t *testing.T) {
	type unregisteredType []byte

	_, ok := LookupAnnotation(reflect.TypeFor[unregisteredType]())
	if ok {
		t.Fatal("expected no annotation for unregistered type")
	}
}

func TestAnnotate_PointerLookup(t *testing.T) {
	// Registration uses non-pointer, lookup uses pointer — should still match
	Annotate[testAnnotatedList](`ssz-max:"20"`)

	tag, ok := LookupAnnotation(reflect.PointerTo(reflect.TypeFor[testAnnotatedList]()))
	if !ok {
		t.Fatal("expected annotation to be found via pointer type")
	}

	if tag != `ssz-max:"20"` {
		t.Fatalf("expected tag %q, got %q", `ssz-max:"20"`, tag)
	}
}

func TestAnnotate_PointerType(t *testing.T) {
	// Annotate with a pointer type parameter — should store the element type
	type ptrTarget []uint32

	Annotate[*ptrTarget](`ssz-max:"15"`)

	tag, ok := LookupAnnotation(reflect.TypeFor[ptrTarget]())
	if !ok {
		t.Fatal("expected annotation to be found for pointer-registered type")
	}

	if tag != `ssz-max:"15"` {
		t.Fatalf("expected tag %q, got %q", `ssz-max:"15"`, tag)
	}
}

func TestLookupAnnotation_NonStringValue(t *testing.T) {
	// Directly store a non-string value to cover the defensive type assertion
	typeAnnotations.Store(reflect.TypeFor[int](), 42)

	_, ok := LookupAnnotation(reflect.TypeFor[int]())
	if ok {
		t.Fatal("expected false for non-string value in registry")
	}

	// Clean up
	typeAnnotations.Delete(reflect.TypeFor[int]())
}

func TestAnnotate_Merge(t *testing.T) {
	type mergeType []uint32

	// Annotations from different places (e.g. a hand-written constraint and a
	// generated ssz-static declaration) are merged rather than overwriting.
	Annotate[mergeType](`ssz-max:"20"`)
	Annotate[mergeType](`ssz-static:"false"`)

	tag, ok := LookupAnnotation(reflect.TypeFor[mergeType]())
	if !ok {
		t.Fatal("expected annotation to be found")
	}
	if !strings.Contains(tag, `ssz-max:"20"`) || !strings.Contains(tag, `ssz-static:"false"`) {
		t.Fatalf("expected merged tag to contain both annotations, got %q", tag)
	}

	// Re-registering an identical full tag must not change the annotation.
	Annotate[mergeType](tag)
	tag2, _ := LookupAnnotation(reflect.TypeFor[mergeType]())
	if tag2 != tag {
		t.Fatalf("re-registering the identical tag changed it: %q -> %q", tag, tag2)
	}
}

func TestAnnotate_DuplicateKeyLastWins(t *testing.T) {
	type dupType []uint32

	// For a duplicated key the most recent registration must win (the new tag is
	// prepended, and StructTag.Lookup returns the first occurrence).
	Annotate[dupType](`ssz-max:"10"`)
	Annotate[dupType](`ssz-max:"20"`)

	tag, _ := LookupAnnotation(reflect.TypeFor[dupType]())
	if v, _ := reflect.StructTag(tag).Lookup("ssz-max"); v != "20" {
		t.Fatalf("expected last registration to win (20), got %q (full tag %q)", v, tag)
	}
}

// LookupAnnotation must return ("", false) for a nil type instead of panicking.
func TestLookupAnnotation_Nil(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("LookupAnnotation panicked on nil type: %v", r)
		}
	}()

	tag, ok := LookupAnnotation(nil)
	if ok || tag != "" {
		t.Errorf("LookupAnnotation(nil) = (%q, %v), want (\"\", false)", tag, ok)
	}
}

// Registrations that alternate between tags used to grow the entry without
// bound, since only the whole merged string was compared.
func TestAnnotateAlternatingRegistrationsDoNotGrow(t *testing.T) {
	type alternatingType []uint32

	first := `ssz-max:"8"`
	second := `ssz-static:"false"`

	Annotate[alternatingType](first)
	Annotate[alternatingType](second)

	merged, ok := LookupAnnotation(reflect.TypeFor[alternatingType]())
	if !ok {
		t.Fatal("expected the annotation to be found")
	}

	for range 5 {
		Annotate[alternatingType](first)
		Annotate[alternatingType](second)
	}

	if again, _ := LookupAnnotation(reflect.TypeFor[alternatingType]()); again != merged {
		t.Errorf("repeated registrations grew the annotation: %q -> %q", merged, again)
	}
}

// Registration is one step, so concurrent callers cannot lose one another's
// tags.
func TestAnnotateConcurrentRegistrations(t *testing.T) {
	type concurrentType []uint32

	tags := []string{`ssz-max:"8"`, `ssz-static:"false"`, `ssz-type:"list"`}

	var wg sync.WaitGroup
	for _, tag := range tags {
		wg.Add(1)
		go func() {
			defer wg.Done()
			Annotate[concurrentType](tag)
		}()
	}
	wg.Wait()

	merged, ok := LookupAnnotation(reflect.TypeFor[concurrentType]())
	if !ok {
		t.Fatal("expected the annotation to be found")
	}
	for _, tag := range tags {
		if !strings.Contains(merged, tag) {
			t.Errorf("%q is missing from %q", tag, merged)
		}
	}
}

type testHashAnnotated struct{}

type testHashAnnotatedLater []uint64

type testHashUnannotated []uint64

// The name an ssz-hash annotation gives is found for the type and its
// pointer, follows later registrations, and costs no lookup while no
// annotation names a hash.
func TestLookupHashAnnotation(t *testing.T) {
	// Start without the registrations of an earlier run (-count), which
	// would make the calls below return before they set hashAnnotated.
	for _, typ := range []reflect.Type{
		reflect.TypeFor[testHashAnnotated](),
		reflect.TypeFor[testHashAnnotatedLater](),
		reflect.TypeFor[testHashUnannotated](),
	} {
		typeAnnotations.Delete(typ)
	}
	was := hashAnnotated.Swap(false)
	defer hashAnnotated.CompareAndSwap(false, was)

	Annotate[testHashUnannotated](`ssz-max:"8"`)
	Annotate[testHashAnnotatedLater](`ssz-max:"8"`)
	if hashAnnotated.Load() {
		t.Fatal("an annotation without ssz-hash marks hashes as annotated")
	}
	if name, ok := LookupHashAnnotation(reflect.TypeFor[testHashAnnotatedLater]()); ok || name != "" {
		t.Errorf("a type without ssz-hash declares %q", name)
	}

	Annotate[testHashAnnotated](`ssz-hash:"first"`)
	Annotate[testHashAnnotatedLater](`ssz-hash:"second"`)
	for typ, want := range map[reflect.Type]string{
		reflect.TypeFor[testHashAnnotated]():       "first",
		reflect.TypeFor[*testHashAnnotated]():      "first",
		reflect.TypeFor[testHashAnnotatedLater]():  "second",
		reflect.TypeFor[testHashUnannotated]():     "",
		reflect.TypeFor[*testHashUnannotated]():    "",
		reflect.TypeFor[map[string]struct{}]():     "",
		reflect.TypeFor[testAnnotatedHashEmpty]():  "",
		reflect.TypeFor[*testAnnotatedHashEmpty](): "",
	} {
		if name, ok := LookupHashAnnotation(typ); name != want || ok != (want != "") {
			t.Errorf("LookupHashAnnotation(%v) = %q, %v; want %q", typ, name, ok, want)
		}
	}
	if name, ok := LookupHashAnnotation(nil); ok || name != "" {
		t.Errorf("LookupHashAnnotation(nil) = %q, %v", name, ok)
	}

	// The newest registration names the hash.
	Annotate[testHashAnnotated](`ssz-hash:"third"`)
	if name, _ := LookupHashAnnotation(reflect.TypeFor[testHashAnnotated]()); name != "third" {
		t.Errorf("a later ssz-hash gives %q, want the newest", name)
	}
}

type testAnnotatedHashEmpty struct{}

var _ = Annotate[testAnnotatedHashEmpty](`ssz-hash:""`)
