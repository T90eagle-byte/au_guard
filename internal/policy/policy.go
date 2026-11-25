package policy

import "example.org/auguard/internal/authn"

type Tool string

const (
	ReadArtifact Tool = "read_artifact"
	HashArtifact Tool = "hash_artifact"
	MarkReviewed Tool = "mark_reviewed"
	IngestEvent  Tool = "ingest_event"
)

func CanInvoke(p authn.Principal, tool Tool) bool {
	if p.ActorID == "" {
		return false
	}
	switch tool {
	case ReadArtifact:
		return p.Role == authn.Reader || p.Role == authn.Operator || p.Role == authn.Administrator
	case HashArtifact, IngestEvent:
		return p.Role == authn.Operator || p.Role == authn.Administrator
	default:
		return false
	}
}

func CanRequestApproval(p authn.Principal, tool Tool) bool {
	return p.ActorID != "" && p.Role == authn.Operator && tool == MarkReviewed
}

func CanConfirm(p authn.Principal) bool {
	return p.ActorID != "" && p.Role == authn.Administrator
}

func CanCancel(p authn.Principal) bool {
	return p.ActorID != "" && p.Role == authn.Administrator
}
