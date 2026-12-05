package shake256

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
)

// DigestFiles computes the b5 digest of a module: a digest over its files, and
// then over that digest together with the digests of its dependencies.
//
// depDigests are the b5 digests of the module's dependencies, each in buf's
// string form, "b5:<hex>". They are sorted here, so the caller does not have to.
//
// The dependencies are part of the digest, and leaving them out is not a
// detail: buf recomputes this when it downloads a module and refuses content
// whose digest does not match the one in buf.lock. A module with a dependency
// therefore got "Digest verification failed ... This may be the result of a
// hand-edited or corrupted buf.lock file, a corrupted local cache, and/or an
// attack". The list existed here with one element in it and nothing ever
// appended to it.
//
// Files are sorted by path before hashing so the output does not depend on the
// order they arrived in.
func DigestFiles(datas []*registryv1.File, depDigests ...string) (*digest, error) {
	digests := ""

	slices.SortFunc(datas, func(a, b *registryv1.File) int {
		if a.Path > b.Path {
			return 1
		} else if a.Path < b.Path {
			return -1
		} else {
			return 0
		}
	})

	for _, v := range datas {
		ioContent := bytes.NewReader(v.Content)
		d, err := NewDigestForContent(ioContent)
		if err != nil {
			return nil, err
		}
		digests += fmt.Sprintf("%s  %s\n", d.String(), v.Path)
	}

	digestOfDigests, err := NewDigestForContent(strings.NewReader(digests))
	if err != nil {
		// Returned, not panicked. This is the only panic on a request path in
		// the server: DigestFiles is called by the upload handler, so a failure
		// here took down the connection serving the push instead of answering
		// it, and the three other NewDigestForContent calls in this same
		// function already return their error.
		return nil, fmt.Errorf("shake256: digest of digests: %w", err)
	}

	digestsForAllFiles, err := newDigest(digestOfDigests.Value())
	if err != nil {
		return nil, err
	}

	// The files digest first, then the dependency digests in sorted order, one
	// per line. This is buf's b5 construction; see
	// bufmodule.getB5DigestForBucketAndDepDigests.
	sortedDeps := slices.Clone(depDigests)
	slices.Sort(sortedDeps)
	digestStrings := append([]string{digestsForAllFiles.String()}, sortedDeps...)

	// Joined with "\n". This was "\n:", which never showed because the slice
	// had exactly one element and a separator between one element is never
	// used. It would have corrupted every digest the moment a dependency was
	// added.
	finalDigest, err := NewDigestForContent(strings.NewReader(strings.Join(digestStrings, "\n")))
	if err != nil {
		return nil, err
	}
	return finalDigest, nil
}
