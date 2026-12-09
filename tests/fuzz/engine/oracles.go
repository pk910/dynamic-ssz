package engine

import (
	"fmt"

	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/hasher"
	"github.com/pk910/dynamic-ssz/tests/fuzz/corpus"
)

func (e *Engine) oracleChecks(entry corpus.TypeEntry, ds *dynssz.DynSsz, instance any) {
	report := func(issueType IssueType, kind, detail string, data []byte) {
		e.reporter.Report(&Issue{
			Type: issueType, TypeName: entry.Name + " [" + kind + "]",
			Details: detail, Data: data,
		})
	}

	encoded, err := ds.MarshalSSZ(instance)
	if err != nil {
		return
	}
	root, err := ds.HashTreeRoot(instance)
	if err != nil {
		return
	}

	e.stats.OracleChecks.Add(1)
	if size, err := ds.SizeSSZ(instance); err == nil && size != len(encoded) {
		report(IssueSizeMismatch, "size", fmt.Sprintf("SizeSSZ=%d len(MarshalSSZ)=%d", size, len(encoded)), encoded)
	}

	keccak := dynssz.WithHashAlgorithm(hasher.Keccak256)
	keccakRoot, keccakErr := ds.HashTreeRoot(instance, keccak)

	if e.reference {
		detail, supported, ok := referenceCheck(instance, encoded, root)
		if supported {
			e.stats.ReferenceChecks.Add(1)
			if !ok {
				report(IssueReferenceMismatch, "reference", detail, encoded)
			}
			// A value with a root under one hash has one under every hash.
			secondRoot, secondErr := ds.HashTreeRoot(instance, dynssz.WithHashAlgorithm(secondHash))
			if secondErr != nil {
				report(IssueReferenceMismatch, "reference", fmt.Sprintf("second hash root: %v", secondErr), encoded)
			} else if detail, ok = referenceSecondHashCheck(instance, secondRoot); !ok {
				report(IssueReferenceMismatch, "reference", detail, encoded)
			}
			if keccakErr != nil {
				report(IssueReferenceMismatch, "reference", fmt.Sprintf("keccak256 root: %v", keccakErr), encoded)
			} else if detail, ok = referenceKeccakCheck(instance, keccakRoot); !ok {
				report(IssueReferenceMismatch, "reference", detail, encoded)
			}
		} else {
			e.stats.ReferenceSkips.Add(1)
		}
	}

	native := e.dsNative
	if entry.Extended {
		native = e.dsNativeExtended
	}
	if native != nil {
		if nativeRoot, err := native.HashTreeRoot(instance); err == nil && nativeRoot != root {
			e.stats.HTRMismatches.Add(1)
			report(IssueHTRMismatch, "fast-vs-native", fmt.Sprintf("fast=%x native=%x", root, nativeRoot), encoded)
		}
		if nativeRoot, err := native.HashTreeRoot(instance, keccak); err == nil && keccakErr == nil && nativeRoot != keccakRoot {
			e.stats.HTRMismatches.Add(1)
			report(IssueHTRMismatch, "keccak256 fast-vs-native", fmt.Sprintf("fast=%x native=%x", keccakRoot, nativeRoot), encoded)
		}
	}

	hh := hasher.NewHasher()
	if err := ds.HashTreeRootWith(instance, hh); err == nil {
		if suppliedRoot, err := hh.HashRoot(); err == nil && suppliedRoot != root {
			e.stats.HTRMismatches.Add(1)
			report(IssueHTRMismatch, "HashTreeRootWith", fmt.Sprintf("public=%x supplied=%x", root, suppliedRoot), encoded)
		}
	}
	for i := 0; i < 2; i++ {
		if repeated, err := ds.HashTreeRoot(instance); err == nil && repeated != root {
			report(IssueNonDeterministic, "determinism", fmt.Sprintf("initial=%x repeat-%d=%x", root, i, repeated), encoded)
			break
		}
	}
}
