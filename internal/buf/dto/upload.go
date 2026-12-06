package dto

import (
	modulev1 "buf.build/gen/go/bufbuild/registry/protocolbuffers/go/buf/registry/module/v1"
	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
)

// ToUploadResponsePB builds the Upload reply, one commit per pushed module.
func ToUploadResponsePB(in []*registryv1.Commit) (*modulev1.UploadResponse, error) {
	commits, err := toCommitsPB(in)
	if err != nil {
		return nil, err
	}
	return &modulev1.UploadResponse{Commits: commits}, nil
}

// FromUploadContentPB converts a single buf.build upload content item to the internal type.
func FromUploadContentPB(in *modulev1.UploadRequest_Content) *registryv1.UploadRequestContent {
	if in == nil {
		return nil
	}
	content := &registryv1.UploadRequestContent{
		ModuleRef: FromModuleRefPB(in.GetModuleRef()),
		Files:     make([]*registryv1.File, 0, len(in.GetFiles())),
		// buf sends this on every push that runs inside a checkout. Dropping it
		// here is why commits.source_control_url has always been empty.
		SourceControlUrl: in.GetSourceControlUrl(),
	}
	for _, f := range in.GetFiles() {
		content.Files = append(content.Files, &registryv1.File{
			Path:    f.GetPath(),
			Content: f.GetContent(),
		})
	}
	return content
}
