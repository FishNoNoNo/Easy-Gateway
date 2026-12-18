// Package protocol defines the canonical request/response model shared by all
// kinds and providers, plus error classification and usage types. It performs no
// IO and knows no upstream wire format.
package protocol

// Kind is the modality of a public model and of the request routed to it.
type Kind string

const (
	KindChat          Kind = "chat"
	KindEmbedding     Kind = "embedding"
	KindImage         Kind = "image"
	KindSpeech        Kind = "speech"
	KindTranscription Kind = "transcription"
	KindTranslation   Kind = "translation"
	KindVideo         Kind = "video"
	KindRerank        Kind = "rerank"
	KindModeration    Kind = "moderation"
	KindRaw           Kind = "raw"
)

// Valid reports whether k is one of the supported kinds.
func (k Kind) Valid() bool {
	switch k {
	case KindChat, KindEmbedding, KindImage, KindSpeech, KindTranscription,
		KindTranslation, KindVideo, KindRerank, KindModeration, KindRaw:
		return true
	}
	return false
}

// IsAudio reports whether k is an audio modality. Audio responses travel in
// the canonical envelope ({id, object, model, created_at, result, usage})
// instead of the upstream's own shape.
func (k Kind) IsAudio() bool {
	switch k {
	case KindSpeech, KindTranscription, KindTranslation:
		return true
	}
	return false
}

// JobStatus is the canonical status of an asynchronous job.
type JobStatus string

const (
	JobQueued     JobStatus = "queued"
	JobInProgress JobStatus = "in_progress"
	JobCompleted  JobStatus = "completed"
	JobFailed     JobStatus = "failed"
	JobCanceled   JobStatus = "canceled"
	JobExpired    JobStatus = "expired"
)

// Terminal reports whether the job status can no longer change.
func (s JobStatus) Terminal() bool {
	switch s {
	case JobCompleted, JobFailed, JobCanceled, JobExpired:
		return true
	}
	return false
}
