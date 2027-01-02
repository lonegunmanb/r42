package nibexec

import (
	"context"

	nibexecutorv1 "github.com/lonegunmanb/sofa/nib/pkg/nibexecutor/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	// ProtocolVersion is the nib.executor.v1 protocol version implemented by r42.
	ProtocolVersion uint32 = 2
	// PluginName identifies this executor plugin during Handshake.
	PluginName = "r42-executor"
	// PluginVersion identifies this build of the executor plugin.
	PluginVersion = "0.1.0"

	// ExecutorResearch is the r42 four-phase research executor identifier.
	ExecutorResearch = "r42.research.v1"
	// ExecutorS3Folder is the r42 S3 folder upload executor identifier.
	ExecutorS3Folder = "r42.s3_folder.v1"
)

var supportedExecutors = []string{ExecutorResearch, ExecutorS3Folder}

func supportedExecutorNames() []string {
	return append([]string(nil), supportedExecutors...)
}

func isSupportedExecutor(name string) bool {
	for _, candidate := range supportedExecutors {
		if candidate == name {
			return true
		}
	}
	return false
}

// BuildExecutorSchemas returns the ExecutorSchema declarations advertised during Handshake.
func BuildExecutorSchemas() []*nibexecutorv1.ExecutorSchema {
	return []*nibexecutorv1.ExecutorSchema{
		{
			Service:     "r42",
			Executor:    ExecutorResearch,
			DisplayName: "r42 Research",
			Version:     PluginVersion,
			TaskKinds: []*nibexecutorv1.TaskKindSchema{
				{
					Kind:        "research",
					DisplayName: "Research",
					Description: "Four-phase collection, collection QC, closed research, and final QC.",
					Stages: []*nibexecutorv1.StageDefinition{
						{Id: "collection", Label: "Collection", Color: "#2563EB"},
						{Id: "collection_qc", Label: "Collection QC", Color: "#7C3AED"},
						{Id: "research", Label: "Research", Color: "#059669"},
						{Id: "final_qc", Label: "Final QC", Color: "#D97706"},
					},
					Capabilities: &nibexecutorv1.TaskCapabilities{
						Checkpoint: true,
						Pause:      true,
						Decision:   true,
						LiveQuery:  true,
					},
				},
			},
		},
		{
			Service:     "r42",
			Executor:    ExecutorS3Folder,
			DisplayName: "r42 S3 Folder",
			Version:     PluginVersion,
			TaskKinds: []*nibexecutorv1.TaskKindSchema{
				{
					Kind:        "s3_folder",
					DisplayName: "S3 Folder Upload",
					Description: "Streams presigned blobs to an external S3/OSS folder with reverse-order rollback.",
					Stages: []*nibexecutorv1.StageDefinition{
						{Id: "upload", Label: "Upload", Color: "#0891B2"},
					},
					Capabilities: &nibexecutorv1.TaskCapabilities{},
				},
			},
		},
	}
}

func handshakeResponse() *nibexecutorv1.HandshakeResponse {
	return &nibexecutorv1.HandshakeResponse{
		PluginName:         PluginName,
		PluginVersion:      PluginVersion,
		ProtocolVersion:    ProtocolVersion,
		SupportedExecutors: supportedExecutorNames(),
		Schemas:            BuildExecutorSchemas(),
	}
}

// Handshake validates the negotiated protocol version and advertises r42 executors.
func (s *Server) Handshake(_ context.Context, req *nibexecutorv1.HandshakeRequest) (*nibexecutorv1.HandshakeResponse, error) {
	if req.GetProtocolVersion() != ProtocolVersion {
		return nil, status.Errorf(codes.FailedPrecondition, "unsupported nib.executor.v1 protocol version %d: want %d", req.GetProtocolVersion(), ProtocolVersion)
	}
	return handshakeResponse(), nil
}
