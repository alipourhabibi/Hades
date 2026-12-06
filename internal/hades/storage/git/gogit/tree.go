package gogit

import (
	"context"
	"fmt"
	"strings"

	"github.com/alipourhabibi/Hades/internal/hades/storage/git"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// ReadFiles opens the repo and resolves ref once, then reads each path.
func (g *GoGitStorage) ReadFiles(_ context.Context, repoPath, ref string, paths []string, fn func(path string, content []byte) error) error {
	repo, err := g.openRepo(repoPath)
	if err != nil {
		return err
	}
	h, err := repo.ResolveRevision(plumbing.Revision(ref))
	if err != nil {
		return git.ErrNotFound
	}
	commit, err := repo.CommitObject(*h)
	if err != nil {
		return git.ErrNotFound
	}
	tree, err := commit.Tree()
	if err != nil {
		return err
	}
	for _, p := range paths {
		f, err := tree.File(p)
		if err != nil {
			return fmt.Errorf("%s: %w", p, git.ErrNotFound)
		}
		content, err := f.Contents()
		if err != nil {
			return err
		}
		if err := fn(p, []byte(content)); err != nil {
			return err
		}
	}
	return nil
}

func (g *GoGitStorage) GetFile(_ context.Context, repoPath, ref, filePath string, maxSize int64) ([]byte, int64, error) {
	repo, err := g.openRepo(repoPath)
	if err != nil {
		return nil, 0, err
	}
	h, err := repo.ResolveRevision(plumbing.Revision(ref))
	if err != nil {
		return nil, 0, git.ErrNotFound
	}
	commit, err := repo.CommitObject(*h)
	if err != nil {
		return nil, 0, git.ErrNotFound
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, 0, err
	}
	f, err := tree.File(filePath)
	if err != nil {
		return nil, 0, git.ErrNotFound
	}
	// The size comes from the object header. A blob over largeObject is not
	// inflated until Contents, so a refused file is never read into memory.
	if maxSize > 0 && f.Size > maxSize {
		return nil, 0, git.ErrTooLarge
	}
	// f.Contents materialises the file as a string and the conversion below
	// copies it again. Both copies are unavoidable while git.Storage.GetFile
	// returns []byte rather than a reader; see REVIEW.md R4.4.
	content, err := f.Contents()
	if err != nil {
		return nil, 0, err
	}
	return []byte(content), int64(len(content)), nil
}

func (g *GoGitStorage) ListFiles(_ context.Context, repoPath, ref, dir string) ([]string, error) {
	repo, err := g.openRepo(repoPath)
	if err != nil {
		return nil, err
	}
	h, err := repo.ResolveRevision(plumbing.Revision(ref))
	if err != nil {
		return nil, git.ErrNotFound
	}
	commit, err := repo.CommitObject(*h)
	if err != nil {
		return nil, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	prefix := ""
	if dir != "" {
		sub, err := tree.Tree(dir)
		if err != nil {
			return nil, git.ErrNotFound
		}
		tree, prefix = sub, strings.Trim(dir, "/")+"/"
	}
	var paths []string
	// The iteration error is returned. Discarding it silently truncated the
	// listing, so a read failure part-way through looked like a small module.
	if err := tree.Files().ForEach(func(f *object.File) error {
		paths = append(paths, prefix+f.Name)
		return nil
	}); err != nil {
		return nil, err
	}
	return paths, nil
}

func (g *GoGitStorage) GetTreeEntries(_ context.Context, repoPath, ref, dir string) ([]*git.TreeEntry, error) {
	repo, err := g.openRepo(repoPath)
	if err != nil {
		return nil, err
	}
	h, err := repo.ResolveRevision(plumbing.Revision(ref))
	if err != nil {
		return nil, git.ErrNotFound
	}
	commit, err := repo.CommitObject(*h)
	if err != nil {
		return nil, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}

	if dir != "" && dir != "." {
		subtree, err := tree.Tree(dir)
		if err != nil {
			return nil, git.ErrNotFound
		}
		tree = subtree
	}

	entries := make([]*git.TreeEntry, 0, len(tree.Entries))
	for _, e := range tree.Entries {
		t := git.TreeEntryTypeFile
		if e.Mode == filemode.Dir {
			t = git.TreeEntryTypeDir
		}
		fullPath := e.Name
		if dir != "" && dir != "." {
			fullPath = dir + "/" + e.Name
		}
		entries = append(entries, &git.TreeEntry{
			Name: e.Name,
			Path: fullPath,
			OID:  e.Hash.String(),
			Type: t,
			// #nosec G115 -- a git file mode fits in 32 bits with room to spare; the proto field is int32.
			Mode: int32(e.Mode),
		})
	}
	return entries, nil
}
