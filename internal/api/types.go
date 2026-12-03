package api

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/runware/runware-cli/internal/api/transport"
)

// RunOptions configures the behavior of Client.Run.
type RunOptions struct {
	// TaskType overrides the task type detected from the model schema.
	// Required when the schema is unavailable or does not encode a task type.
	TaskType string

	// DeliveryMethod overrides the delivery method resolved from the model schema.
	// Accepted values: "sync", "async". Empty means resolve from schema or payload.
	DeliveryMethod string

	// PollInterval is the interval between reads while Run waits for a result:
	// getResponse polls, and getTaskDetails reads of a sync task whose reply was
	// lost. Defaults to 2 seconds when zero.
	PollInterval time.Duration

	// OnProgress is called with the reported progress percentage (0–100) during async
	// polling. It may be nil.
	OnProgress func(int)

	// OnSubmit is called with the task Run sent, once the API has taken it and
	// before Run polls for its result or, with NoWait, returns. It may be nil.
	OnSubmit func(Submission)

	// NoWait makes Run return the acknowledgment of an async submission instead
	// of polling for its result, which runware result collects later. A sync
	// task (ErrNoWaitSync), or one whose schema offers no async delivery
	// (ErrNoWaitNoAsync), is refused before it is sent, since it cannot be
	// collected later.
	NoWait bool

	// Validate enables client-side validation of required and conditional
	// constraints against the model schema. Off by default so the API remains the
	// source of truth for requirements (the fetched schema can disagree with the
	// live API).
	Validate bool
}

// Submission is a task Run sent: the taskUUID and taskType it sent.
type Submission struct {
	TaskUUID uuid.UUID
	TaskType string
}

// ImageInferenceRequest contains fields for the imageInference task type.
type ImageInferenceRequest struct {
	TaskType       TaskType     `json:"taskType"`
	TaskUUID       uuid.UUID    `json:"taskUUID"`
	PositivePrompt string       `json:"positivePrompt"`
	NegativePrompt string       `json:"negativePrompt,omitempty"`
	Model          string       `json:"model"`
	Width          int          `json:"width"`
	Height         int          `json:"height"`
	Steps          int          `json:"steps,omitempty"`
	NumberResults  int          `json:"numberResults"`
	CFGScale       float64      `json:"CFGScale,omitempty"`
	Scheduler      string       `json:"scheduler,omitempty"`
	Seed           int64        `json:"seed,omitempty"`
	OutputFormat   OutputFormat `json:"outputFormat,omitempty"`
	InputImage     string       `json:"inputImage,omitempty"`
	Strength       float64      `json:"strength,omitempty"`
	MaskImage      string       `json:"maskImage,omitempty"`
}

// ImageInferenceResult is a single image result from the API.
type ImageInferenceResult struct {
	TaskType  TaskType  `json:"taskType"`
	TaskUUID  uuid.UUID `json:"taskUUID"`
	ImageUUID uuid.UUID `json:"imageUUID"`
	ImageURL  string    `json:"imageURL"`
	Seed      int64     `json:"seed"`
}

// ImageUploadRequest is the request payload for the imageUpload task.
type ImageUploadRequest struct {
	TaskType TaskType  `json:"taskType"`
	TaskUUID uuid.UUID `json:"taskUUID"`
	Image    string    `json:"image"`
}

// ImageUploadResult is the response from an imageUpload task. ImageUUID is the
// stored asset identifier, reusable as input for other tasks.
type ImageUploadResult struct {
	TaskType  TaskType  `json:"taskType"`
	TaskUUID  uuid.UUID `json:"taskUUID"`
	ImageUUID uuid.UUID `json:"imageUUID"`
}

// MediaStorageRequest is the request payload for the mediaStorage task. Operation
// is "upload" or "delete". Media is the asset (publicly accessible URL, data URI,
// or base64 string) for upload, or the mediaUUID to remove for delete.
type MediaStorageRequest struct {
	TaskType  TaskType  `json:"taskType"`
	TaskUUID  uuid.UUID `json:"taskUUID"`
	Operation string    `json:"operation"`
	Media     string    `json:"media"`
}

// MediaStorageResult is the response from a mediaStorage task. MediaURL is set
// only for the upload operation; delete returns just the MediaUUID that was removed.
type MediaStorageResult struct {
	TaskType  TaskType  `json:"taskType"`
	TaskUUID  uuid.UUID `json:"taskUUID"`
	Operation string    `json:"operation"`
	MediaUUID uuid.UUID `json:"mediaUUID"`
	MediaURL  string    `json:"mediaURL,omitempty"`
}

// PingRequest is the request payload for the ping task.
type PingRequest struct {
	TaskType TaskType  `json:"taskType"`
	TaskUUID uuid.UUID `json:"taskUUID"`
}

// PingResult is the response from a ping task.
type PingResult struct {
	TaskType TaskType `json:"taskType"`
	Pong     bool     `json:"pong"`
}

// AccountManagementRequest is the request payload for the accountManagement task.
type AccountManagementRequest struct {
	TaskType  TaskType  `json:"taskType"`
	TaskUUID  uuid.UUID `json:"taskUUID"`
	Operation string    `json:"operation"`
}

// AccountResult is the response from accountManagement getDetails.
type AccountResult struct {
	TaskType         TaskType     `json:"taskType"`
	TaskUUID         uuid.UUID    `json:"taskUUID"`
	OrganizationUUID uuid.UUID    `json:"organizationUUID"`
	OrganizationName string       `json:"organizationName"`
	AIRSource        string       `json:"AIRSource,omitempty"`
	Balance          float64      `json:"balance"`
	Team             []TeamMember `json:"team,omitempty"`
	APIKeys          []APIKeyInfo `json:"apiKeys,omitempty"`
	Usage            AccountUsage `json:"usage"`
}

// TeamMember is a member of the organization.
type TeamMember struct {
	Name     string    `json:"name"`
	Email    string    `json:"email"`
	Roles    []string  `json:"roles"`
	JoinedAt time.Time `json:"joinedAt,omitzero" yaml:"joinedat,omitempty"`
}

// APIKeyInfo describes a single API key on the account.
type APIKeyInfo struct {
	Name string `json:"name"`
	// APIKey is the key's public ident (its first 16 characters) followed by
	// "*" for the secret half, which the API never returns.
	APIKey      string    `json:"apiKey"`
	Description string    `json:"description,omitempty"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"createdAt"`
	LastUsedAt  time.Time `json:"lastUsedAt,omitzero" yaml:"lastusedat,omitempty"`
	Requests    int       `json:"requests,omitempty"`
}

type AccountUsage struct {
	Total      UsagePeriod `json:"total"`
	Today      UsagePeriod `json:"today"`
	Last7Days  UsagePeriod `json:"last7Days"`
	Last30Days UsagePeriod `json:"last30Days"`
}

type UsagePeriod struct {
	Credits  float64 `json:"credits"`
	Requests int     `json:"requests"`
}

// VideoInferenceRequest contains fields for the videoInference task type.
type VideoInferenceRequest struct {
	TaskType       TaskType       `json:"taskType"`
	TaskUUID       uuid.UUID      `json:"taskUUID"`
	Model          string         `json:"model"`
	PositivePrompt string         `json:"positivePrompt,omitempty"`
	NegativePrompt string         `json:"negativePrompt,omitempty"`
	Width          int            `json:"width,omitempty"`
	Height         int            `json:"height,omitempty"`
	Duration       float64        `json:"duration,omitempty"`
	Steps          int            `json:"steps,omitempty"`
	CFGScale       float64        `json:"CFGScale,omitempty"`
	Seed           int64          `json:"seed,omitempty"`
	NumberResults  int            `json:"numberResults,omitempty"`
	OutputFormat   OutputFormat   `json:"outputFormat,omitempty"`
	DeliveryMethod DeliveryMethod `json:"deliveryMethod,omitempty"`
	FrameImages    []FrameImage   `json:"frameImages,omitempty"`
	IncludeCost    bool           `json:"includeCost,omitempty"`
}

// FrameImage constrains a specific frame with an input image.
type FrameImage struct {
	InputImage string `json:"inputImage"`
	Frame      any    `json:"frame"` // "first", "last", or int
}

// VideoInferenceResult is a single video result from the API.
type VideoInferenceResult struct {
	TaskType  TaskType  `json:"taskType"`
	TaskUUID  uuid.UUID `json:"taskUUID"`
	Status    string    `json:"status,omitempty"`
	VideoUUID uuid.UUID `json:"videoUUID"`
	VideoURL  string    `json:"videoURL,omitempty"`
	MediaUUID uuid.UUID `json:"mediaUUID"`
	MediaURL  string    `json:"mediaURL,omitempty"`
	Seed      int64     `json:"seed,omitempty"`
	Cost      float64   `json:"cost,omitempty"`
}

// GetResponseRequest is used to poll for async task results.
type GetResponseRequest struct {
	TaskType TaskType  `json:"taskType"`
	TaskUUID uuid.UUID `json:"taskUUID"`
}

// GetTaskDetailsRequest asks for the recorded request and response of a task.
type GetTaskDetailsRequest struct {
	TaskType TaskType  `json:"taskType"`
	TaskUUID uuid.UUID `json:"taskUUID"`
}

// taskDetailsItem is the part of a getTaskDetails item that carries the task's
// outcome, a taskDetailsResponse. It is null while the task runs.
type taskDetailsItem struct {
	Response json.RawMessage `json:"response"`
}

type taskDetailsResponse struct {
	Data   []json.RawMessage        `json:"data"`
	Errors []transport.RunwareError `json:"errors"`
	// Response is where getTaskDetails has been seen to record a failure that
	// came after the server's sync wait, with its error as one object, not the
	// documented list. It stays raw, since that form is not documented.
	Response json.RawMessage `json:"response"`
}

// namingTask returns e, naming taskID when it names no task: in its fields, and
// in RawItem, which the CLI prints in their place. A RawItem that is not an
// object, such as null, is dropped, so the CLI prints the fields instead.
func namingTask(e *transport.RunwareError, taskID uuid.UUID) *transport.RunwareError {
	if e.TaskUUID != "" {
		return e
	}
	e.TaskUUID = taskID.String()
	var item map[string]json.RawMessage
	if json.Unmarshal(e.RawItem, &item) != nil || item == nil {
		e.RawItem = nil
		return e
	}
	if quoted, err := json.Marshal(e.TaskUUID); err == nil {
		item["taskUUID"] = quoted
		if raw, err := json.Marshal(item); err == nil {
			e.RawItem = raw
		}
	}
	return e
}

// nestedFailure is a failure recorded in taskDetailsResponse.Response. Each
// part stays raw and is read on its own: the form is not documented, so a
// part of another type must not hide the error code.
type nestedFailure struct {
	TaskType json.RawMessage `json:"taskType"`
	TaskUUID json.RawMessage `json:"taskUUID"`
	Errors   json.RawMessage `json:"errors"`
}

// nestedError is the error of a nestedFailure.
type nestedError struct {
	ErrorCode         json.RawMessage `json:"errorCode"`
	AdditionalDetails json.RawMessage `json:"additionalDetails"`
}

// nestedErrorDetails holds what a nestedError says of the failure.
type nestedErrorDetails struct {
	ResponseContent json.RawMessage `json:"responseContent"`
}

// nestedFailure returns the error of a failure recorded in Response, naming
// taskID when the failure names no task, or nil when Response holds no error
// code this client can read.
func (r taskDetailsResponse) nestedFailure(taskID uuid.UUID) *transport.RunwareError {
	var failure nestedFailure
	var nested nestedError
	if json.Unmarshal(r.Response, &failure) == nil && json.Unmarshal(failure.Errors, &nested) == nil {
		if code := rawString(nested.ErrorCode); code != "" {
			taskUUID := rawString(failure.TaskUUID)
			if taskUUID == "" {
				taskUUID = taskID.String()
			}
			return transport.CreateRunwareError(code, nested.message(code), transport.RunwareErrorDetails{
				TaskType: rawString(failure.TaskType),
				TaskUUID: taskUUID,
			})
		}
	}
	return nil
}

// message is what the provider said of the failure, when that is text, or
// code.
func (e nestedError) message(code string) string {
	var details nestedErrorDetails
	if json.Unmarshal(e.AdditionalDetails, &details) == nil {
		if content := rawString(details.ResponseContent); content != "" {
			return content
		}
	}
	return code
}

// rawString returns raw as a string when it is a JSON string, and "" when it is
// anything else.
func rawString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// pollResponseItem is the minimal shape of each item returned by a getResponse
// poll call. Status is "success", "processing", or "error"; Progress is the
// completion percentage reported for "processing" items.
type pollResponseItem struct {
	TaskType string `json:"taskType"`
	Status   string `json:"status"`
	Progress int    `json:"progress"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}

// AudioInferenceRequest contains fields for the audioInference task type.
type AudioInferenceRequest struct {
	TaskType       TaskType       `json:"taskType"`
	TaskUUID       uuid.UUID      `json:"taskUUID"`
	Model          string         `json:"model"`
	PositivePrompt string         `json:"positivePrompt,omitempty"`
	Duration       float64        `json:"duration"`
	NumberResults  int            `json:"numberResults"`
	OutputFormat   OutputFormat   `json:"outputFormat,omitempty"`
	DeliveryMethod DeliveryMethod `json:"deliveryMethod,omitempty"`
	IncludeCost    bool           `json:"includeCost,omitempty"`
	AudioSettings  *AudioSettings `json:"audioSettings,omitempty"`
}

// AudioSettings configures technical audio quality parameters.
type AudioSettings struct {
	SampleRate int `json:"sampleRate,omitempty"`
	Bitrate    int `json:"bitrate,omitempty"`
}

// AudioInferenceResult is a single audio result from the API.
type AudioInferenceResult struct {
	TaskType  TaskType  `json:"taskType"`
	TaskUUID  uuid.UUID `json:"taskUUID"`
	Status    string    `json:"status,omitempty"`
	AudioUUID uuid.UUID `json:"audioUUID"`
	AudioURL  string    `json:"audioURL,omitempty"`
	Cost      float64   `json:"cost,omitempty"`
}

// Message represents a single message in a text inference conversation.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// TextInferenceRequest contains fields for the textInference task type.
type TextInferenceRequest struct {
	TaskType      TaskType     `json:"taskType"`
	TaskUUID      uuid.UUID    `json:"taskUUID"`
	Model         string       `json:"model"`
	Messages      []Message    `json:"messages"`
	MaxTokens     int          `json:"maxTokens,omitempty"`
	Temperature   float64      `json:"temperature,omitempty"`
	TopP          float64      `json:"topP,omitempty"`
	TopK          int          `json:"topK,omitempty"`
	Seed          int64        `json:"seed,omitempty"`
	StopSequences []string     `json:"stopSequences,omitempty"`
	NumberResults int          `json:"numberResults,omitempty"`
	SystemPrompt  string       `json:"systemPrompt,omitempty"`
	OutputFormat  OutputFormat `json:"outputFormat,omitempty"`
	IncludeCost   bool         `json:"includeCost,omitempty"`
}

// TextInferenceUsage contains token usage statistics.
type TextInferenceUsage struct {
	InputTokens  int `json:"inputTokens,omitempty"`
	OutputTokens int `json:"outputTokens,omitempty"`
	TotalTokens  int `json:"totalTokens,omitempty"`
}

// TextInferenceResult is a single text result from the API.
type TextInferenceResult struct {
	TaskType     TaskType           `json:"taskType"`
	TaskUUID     uuid.UUID          `json:"taskUUID"`
	Text         string             `json:"text"`
	FinishReason string             `json:"finishReason,omitempty"`
	Usage        TextInferenceUsage `json:"usage"`
	Cost         float64            `json:"cost,omitempty"`
}

// ModelSearchRequest contains fields for the modelSearch task type.
type ModelSearchRequest struct {
	TaskType     TaskType  `json:"taskType"`
	TaskUUID     uuid.UUID `json:"taskUUID"`
	Search       string    `json:"search,omitempty"`
	Source       string    `json:"source,omitempty"`
	Category     string    `json:"category,omitempty"`
	Architecture string    `json:"architecture,omitempty"`
	Capabilities []string  `json:"capabilities,omitempty"`
	Visibility   string    `json:"visibility,omitempty"`
	Limit        int       `json:"limit,omitempty"`
	Offset       int       `json:"offset,omitempty"`
	Sort         string    `json:"sort,omitempty"`
}

// ModelTags decodes a JSON array of strings. Non-string elements (e.g. internal
// numeric IDs returned when a server-side join fails) are silently dropped.
type ModelTags []string

func (s *ModelTags) UnmarshalJSON(data []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	result := make([]string, 0, len(raw))
	for _, r := range raw {
		var str string
		if err := json.Unmarshal(r, &str); err == nil {
			result = append(result, str)
		}
	}
	*s = result
	return nil
}

// ModelSearchResponse is the response wrapper from modelSearch.
type ModelSearchResponse struct {
	TaskType     TaskType      `json:"taskType"`
	TaskUUID     uuid.UUID     `json:"taskUUID"`
	Results      []ModelResult `json:"results"`
	TotalResults int           `json:"totalResults"`
}

// ModelResult is a single model from the search results.
type ModelResult struct {
	AIR                      string    `json:"air"`
	Name                     string    `json:"name"`
	Category                 string    `json:"category"`
	Architecture             string    `json:"architecture"`
	Capabilities             []string  `json:"capabilities"`
	Source                   string    `json:"source"`
	HeroImage                string    `json:"heroImage"`
	Private                  bool      `json:"private"`
	IsFavorite               *bool     `json:"isFavorite,omitempty"`
	Provider                 string    `json:"provider,omitempty"`
	ShortDescription         string    `json:"shortDescription,omitempty"`
	PositiveTriggerWords     string    `json:"positiveTriggerWords,omitempty"`
	NegativeTriggerWords     string    `json:"negativeTriggerWords,omitempty"`
	Comment                  string    `json:"comment,omitempty"`
	Type                     string    `json:"type,omitempty"`
	Version                  string    `json:"version,omitempty"`
	Tags                     ModelTags `json:"tags,omitempty"`
	AddedUnixTimestamp       int64     `json:"addedUnixTimestamp,omitempty"`
	UpdatedDateUnixTimestamp int64     `json:"updatedDateUnixTimestamp,omitempty"`
	FloatingPoint            string    `json:"floatingPoint,omitempty"`
	UniqueIdentifier         string    `json:"uniqueIdentifier,omitempty"`
	DefaultWidth             int       `json:"defaultWidth,omitempty"`
	DefaultHeight            int       `json:"defaultHeight,omitempty"`
	DefaultSteps             int       `json:"defaultSteps,omitempty"`
	DefaultCFG               float64   `json:"defaultCFG,omitempty"`
	DefaultScheduler         string    `json:"defaultScheduler,omitempty"`
	DefaultStrength          float64   `json:"defaultStrength,omitempty"`
	DefaultWeight            float64   `json:"defaultWeight,omitempty"`
	DefaultFPS               int       `json:"defaultFPS,omitempty"`
	DefaultNumberOfFrames    int       `json:"defaultNumberOfFrames,omitempty"`
	DefaultDuration          float64   `json:"defaultDuration,omitempty"`
}

// ModelUploadRequest contains fields for the modelUpload task type.
// Optional non-string fields are pointers so they are omitted from the payload
// unless explicitly set.
type ModelUploadRequest struct {
	TaskType             TaskType  `json:"taskType"`
	TaskUUID             uuid.UUID `json:"taskUUID"`
	Category             string    `json:"category"`
	Name                 string    `json:"name"`
	Version              string    `json:"version"`
	DownloadURL          string    `json:"downloadURL"`
	Architecture         string    `json:"architecture"`
	Format               string    `json:"format,omitempty"`
	Type                 string    `json:"type,omitempty"`
	AIR                  string    `json:"air,omitempty"`
	UniqueIdentifier     string    `json:"uniqueIdentifier,omitempty"`
	HeroImageURL         string    `json:"heroImageURL,omitempty"`
	Tags                 []string  `json:"tags,omitempty"`
	ShortDescription     string    `json:"shortDescription,omitempty"`
	Comment              string    `json:"comment,omitempty"`
	Private              *bool     `json:"private,omitempty"`
	DefaultCFG           *float64  `json:"defaultCFG,omitempty"`
	DefaultSteps         *int      `json:"defaultSteps,omitempty"`
	DefaultScheduler     string    `json:"defaultScheduler,omitempty"`
	DefaultStrength      *float64  `json:"defaultStrength,omitempty"`
	DefaultWeight        *float64  `json:"defaultWeight,omitempty"`
	PositiveTriggerWords string    `json:"positiveTriggerWords,omitempty"`
}

// ModelUploadResult is a single status/result frame from the modelUpload
// pipeline. Status progresses validated → downloaded → optimized → stored →
// ready, or terminates with a failure status such as "failed" or "error downloading".
type ModelUploadResult struct {
	TaskType TaskType  `json:"taskType"`
	TaskUUID uuid.UUID `json:"taskUUID"`
	Status   string    `json:"status"`
	Message  string    `json:"message,omitempty"`
	AIR      string    `json:"air,omitempty"`
}

// ModelUploadOptions configures the behavior of Client.ModelUpload.
type ModelUploadOptions struct {
	// OnStatus is called for each intermediate pipeline status
	// (validated, downloaded, optimized, stored). It may be nil.
	OnStatus func(status, message string)
}

// ModelSchema is the response from the schema resolve endpoint.
type ModelSchema struct {
	RequestSchema  json.RawMessage `json:"requestSchema"`
	ResponseSchema json.RawMessage `json:"responseSchema"`
	Documentation  string          `json:"documentation"`
}
