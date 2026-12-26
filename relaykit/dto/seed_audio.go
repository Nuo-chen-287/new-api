package dto

type SeedAudioRequest struct {
	BaseRequest
	Model         string             `json:"model"`
	Content       []SeedAudioContent `json:"content"`
	OutputFormat  string             `json:"output_format,omitempty"`
	AudioConfig   *SeedAudioConfig   `json:"audio_config,omitempty"`
	DubbingConfig *SeedDubbingConfig `json:"dubbing_config,omitempty"`
	Include       []string           `json:"include,omitempty"`
	Watermark     *bool              `json:"watermark,omitempty"`
	Stream        *bool              `json:"stream,omitempty"`
}

func (r *SeedAudioRequest) SetModelName(name string) { r.Model = name }

type SeedAudioContent struct {
	Type     string        `json:"type"`
	Role     string        `json:"role,omitempty"`
	Text     string        `json:"text,omitempty"`
	AudioURL *SeedMediaURL `json:"audio_url,omitempty"`
	ImageURL *SeedMediaURL `json:"image_url,omitempty"`
	VideoURL *SeedMediaURL `json:"video_url,omitempty"`
}

type SeedMediaURL struct {
	URL string `json:"url"`
}

type SeedAudioConfig struct {
	SampleRate   *int `json:"sample_rate,omitempty"`
	SpeechRate   *int `json:"speech_rate,omitempty"`
	LoudnessRate *int `json:"loudness_rate,omitempty"`
	PitchRate    *int `json:"pitch_rate,omitempty"`
}

type SeedDubbingConfig struct {
	TargetLanguage      string `json:"target_language"`
	DialogueEnhancement string `json:"dialogue_enhancement,omitempty"`
	CustomSubtitle      *struct {
		Format string `json:"format"`
		URL    string `json:"url"`
	} `json:"custom_subtitle,omitempty"`
	Glossaries []struct {
		Source string `json:"source"`
		Target string `json:"target,omitempty"`
	} `json:"glossaries,omitempty"`
}
