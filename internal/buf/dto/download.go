package dto

import (
	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
)

// ToContentPB converts internal download content to the buf.build wire type.
func ToContentPB(in *registryv1.DownloadResponseContent) (*modulev1.DownloadResponse_Content, error) {
	cmt, err := ToCommitPB(in.GetCommit())
	if err != nil {
		return nil, err
	}
	files := make([]*modulev1.File, 0, len(in.GetFiles()))
	for _, f := range in.GetFiles() {
		files = append(files, &modulev1.File{
			Path:    f.GetPath(),
			Content: f.GetContent(),
		})
	}
	return &modulev1.DownloadResponse_Content{
		Commit: cmt,
		Files:  files,
	}, nil
}
