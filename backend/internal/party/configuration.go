package party

import (
	"context"
	"strings"
	"unicode/utf8"

	"birthday-party/backend/internal/locale"
)

const ErrInvalidConfiguration Error = "invalid_configuration"

type InvitationText struct {
	Title       *string `json:"title"`
	Description *string `json:"description"`
}

type InvitationCopy struct {
	InvitationText
	Locales map[string]InvitationText `json:"locales"`
}

// Theme names the app's base look.
type Theme string

const (
	ThemeDark  Theme = "dark"
	ThemeLight Theme = "light"
)

// Appearance is the look the host picks for the whole app.
type Appearance struct {
	Theme  Theme  `json:"theme"`
	Accent string `json:"accent"` // "#rrggbb", lower case
}

// DefaultAccent is the orange the app was designed with.
const DefaultAccent = "#ff6a1f"

// PublicConfiguration contains only content displayed before invitation activation.
type PublicConfiguration struct {
	Age        int            `json:"age"`
	Invitation InvitationCopy `json:"invitation"`
	Appearance Appearance     `json:"appearance"`
}

type Configuration struct {
	PublicConfiguration
	ImageSizeMB int `json:"imageSizeMB"`
	VideoSizeMB int `json:"videoSizeMB"`
	// ChunkSizeMB is the largest media request a browser sends: a bigger file
	// arrives in several. Hosts set it under what their proxy lets through.
	ChunkSizeMB int `json:"chunkSizeMB"`
	// WhatsAppMessage is the host's text sent with each invitation link, where
	// {name} and {link} are replaced. Null uses the interface's own message.
	WhatsAppMessage *string `json:"whatsappMessage"`
	// WaitingMessage greets guests who came in before the welcome's first
	// step. Null keeps the interface's line.
	WaitingMessage *string `json:"waitingMessage"`
}

const (
	// DefaultChunkSizeMB stays under the 100 MB that common proxies accept in
	// one request.
	DefaultChunkSizeMB = 50
	// MaxWhatsAppMessage bounds the host's invitation message, in characters.
	MaxWhatsAppMessage = 1000
	// MaxWaitingMessage bounds the waiting message, in characters.
	MaxWaitingMessage = 2000
)

type ConfigurationActor struct {
	GuestID     int64
	SessionHash string
}

type ConfigurationRepository interface {
	Configuration(context.Context) (Configuration, error)
	SaveConfiguration(context.Context, ConfigurationActor, Configuration) error
}

type ConfigurationService struct{ repository ConfigurationRepository }

func NewConfiguration(repository ConfigurationRepository) *ConfigurationService {
	return &ConfigurationService{repository: repository}
}

func (s *ConfigurationService) Get(ctx context.Context) (Configuration, error) {
	return s.repository.Configuration(ctx)
}

func (s *ConfigurationService) Update(ctx context.Context, actor ConfigurationActor, input Configuration) (Configuration, error) {
	normalized, err := NormalizeConfiguration(input)
	if err != nil {
		return Configuration{}, err
	}
	return normalized, s.repository.SaveConfiguration(ctx, actor, normalized)
}

func DefaultConfiguration() Configuration {
	locales := make(map[string]InvitationText, len(locale.Supported()))
	for _, tag := range locale.Supported() {
		locales[tag] = InvitationText{}
	}
	return Configuration{
		PublicConfiguration: PublicConfiguration{
			Age: 30, Invitation: InvitationCopy{Locales: locales},
			Appearance: Appearance{Theme: ThemeDark, Accent: DefaultAccent},
		},
		ImageSizeMB: 15,
		VideoSizeMB: 100,
		ChunkSizeMB: DefaultChunkSizeMB,
	}
}

func NormalizeConfiguration(input Configuration) (Configuration, error) {
	return normalizeConfiguration(input, true)
}

// NormalizeInitialConfiguration preserves legacy copy that predates editor limits.
func NormalizeInitialConfiguration(input Configuration) (Configuration, error) {
	return normalizeConfiguration(input, false)
}

func normalizeConfiguration(input Configuration, restrictText bool) (Configuration, error) {
	if input.Age < 1 || input.Age > 150 || input.ImageSizeMB < 1 || input.ImageSizeMB > 1024 || input.VideoSizeMB < 1 || input.VideoSizeMB > 1024 || input.ChunkSizeMB < 1 || input.ChunkSizeMB > 1024 {
		return input, ErrInvalidConfiguration
	}
	appearance, ok := normalizeAppearance(input.Appearance)
	if !ok {
		return input, ErrInvalidConfiguration
	}
	input.Appearance = appearance
	text, err := normalizeInvitationText(input.Invitation.InvitationText, restrictText)
	if err != nil {
		return input, err
	}
	input.Invitation.InvitationText = text
	supported := locale.Supported()
	if len(input.Invitation.Locales) != len(supported) {
		return input, ErrInvalidConfiguration
	}
	locales := make(map[string]InvitationText, len(supported))
	for _, tag := range supported {
		text, exists := input.Invitation.Locales[tag]
		if !exists {
			return input, ErrInvalidConfiguration
		}
		normalized, err := normalizeInvitationText(text, restrictText)
		if err != nil {
			return input, err
		}
		locales[tag] = normalized
	}
	input.Invitation.Locales = locales
	if input.WhatsAppMessage, ok = optionalText(input.WhatsAppMessage, MaxWhatsAppMessage); !ok {
		return input, ErrInvalidConfiguration
	}
	if input.WaitingMessage, ok = optionalText(input.WaitingMessage, MaxWaitingMessage); !ok {
		return input, ErrInvalidConfiguration
	}
	return input, nil
}

// optionalText trims a host's text; an emptied one falls back to the
// interface's (nil). It reports false over limit characters.
func optionalText(text *string, limit int) (*string, bool) {
	if text == nil {
		return nil, true
	}
	trimmed := strings.TrimSpace(*text)
	if utf8.RuneCountInString(trimmed) > limit {
		return nil, false
	}
	if trimmed == "" {
		return nil, true
	}
	return &trimmed, true
}

func normalizeAppearance(input Appearance) (Appearance, bool) {
	if input.Theme != ThemeDark && input.Theme != ThemeLight {
		return input, false
	}
	accent := strings.ToLower(input.Accent)
	if len(accent) != 7 || accent[0] != '#' {
		return input, false
	}
	for _, digit := range accent[1:] {
		if !strings.ContainsRune("0123456789abcdef", digit) {
			return input, false
		}
	}
	return Appearance{Theme: input.Theme, Accent: accent}, true
}

func normalizeInvitationText(input InvitationText, restrictText bool) (InvitationText, error) {
	trim := func(value *string, limit int) (*string, error) {
		if value == nil {
			return nil, nil
		}
		text := strings.TrimSpace(*value)
		if restrictText && utf8.RuneCountInString(text) > limit {
			return nil, ErrInvalidConfiguration
		}
		return &text, nil
	}
	title, err := trim(input.Title, 200)
	if err != nil {
		return input, err
	}
	description, err := trim(input.Description, 2000)
	return InvitationText{Title: title, Description: description}, err
}
