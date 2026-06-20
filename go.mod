module terva-ext-memory

go 1.22

// The terva Go SDK is the public extension-author surface. Pinned to a published
// release that ships extension protocol 3 (v0.108.0+) and vendored: run.sh builds
// with -mod=vendor, so the binary builds offline and the installed copy is
// self-contained, never depending on a local checkout. This mirrors zot-web's
// vendored, offline-build convention. To move to a newer SDK: bump the require,
// then re-`go mod vendor`. (A local checkout can still be wired in for dev with a
// temporary `replace terva.sh/terva => ../terva` + re-vendor — drop it before release.)
require terva.sh/terva v0.108.1
