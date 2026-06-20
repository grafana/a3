// Package a3sigil adapts a3 run lifecycle callbacks to Sigil generations.
//
// The Sigil-backed handler is optional and imports the Sigil Go SDK, which is
// not required for normal a3 builds. Build or test this package with the
// a3sigil build tag to include the adapter implementation.
package a3sigil
