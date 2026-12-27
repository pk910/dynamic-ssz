module github.com/pk910/dynamic-ssz/tests/fuzz

go 1.25.0

tool github.com/pk910/dynamic-ssz/dynssz-gen

require github.com/pk910/dynamic-ssz v1.5.0

require (
	github.com/pk910/hashtree-bindings v0.2.7-0.20261227213444-3634db205927 // indirect
	golang.org/x/mod v0.23.0 // indirect
	golang.org/x/sync v0.11.0 // indirect
	golang.org/x/tools v0.30.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace github.com/pk910/dynamic-ssz => ../../
