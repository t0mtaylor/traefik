// BOOMCast - Binary Podcast Feed Format
// A modern binary alternative to RSS/XML podcast feeds built on BOOM.
// https://github.com/t0mtaylor/boom-format

package boom

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// BOOMCast version
const BOOMCastVersion = "1.0"

// MIME types
const (
	MIMETypeFeed    = "application/x-boomcast"
	MIMETypeEpisode = "application/x-boomcast+episode"
)

// File extensions
const (
	FileExtFeed    = ".boomcast"
	FileExtEpisode = ".boomep"
)

// ============================================================================
// SOCIAL & PLATFORM TYPES
// ============================================================================

// BOOMCastSocial contains social media links
type BOOMCastSocial struct {
	Twitter   string `json:"twitter,omitempty"`
	Instagram string `json:"instagram,omitempty"`
	TikTok    string `json:"tiktok,omitempty"`
	YouTube   string `json:"youtube,omitempty"`
	Facebook  string `json:"facebook,omitempty"`
	LinkedIn  string `json:"linkedin,omitempty"`
	Mastodon  string `json:"mastodon,omitempty"`
	Bluesky   string `json:"bluesky,omitempty"`
	Threads   string `json:"threads,omitempty"`
	Discord   string `json:"discord,omitempty"`
	Reddit    string `json:"reddit,omitempty"`
	Twitch    string `json:"twitch,omitempty"`
}

// BOOMCastPlatforms contains platform-specific distribution IDs
type BOOMCastPlatforms struct {
	Spotify       string `json:"spotify,omitempty"`
	ApplePodcasts string `json:"apple_podcasts,omitempty"`
	GooglePodcast string `json:"google_podcasts,omitempty"`
	AmazonMusic   string `json:"amazon_music,omitempty"`
	YouTubeMusic  string `json:"youtube_music,omitempty"`
	Deezer        string `json:"deezer,omitempty"`
	Stitcher      string `json:"stitcher,omitempty"`
	PocketCasts   string `json:"pocket_casts,omitempty"`
	Overcast      string `json:"overcast,omitempty"`
	Castbox       string `json:"castbox,omitempty"`
	Podchaser     string `json:"podchaser,omitempty"`
	PodcastIndex  string `json:"podcast_index,omitempty"`
	Podbean       string `json:"podbean,omitempty"`
	IHeart        string `json:"iheart,omitempty"`
	TuneIn        string `json:"tunein,omitempty"`
}

// BOOMCastMonetization contains monetization/support links
type BOOMCastMonetization struct {
	Patreon        string `json:"patreon,omitempty"`
	BuyMeACoffee   string `json:"buymeacoffee,omitempty"`
	Kofi           string `json:"kofi,omitempty"`
	GitHubSponsors string `json:"github_sponsors,omitempty"`
	PayPal         string `json:"paypal,omitempty"`
	Stripe         string `json:"stripe,omitempty"`
	Merchandise    string `json:"merchandise,omitempty"`
	Members        string `json:"members,omitempty"`
}

// BOOMCastValue4ValueRecipient represents a payment recipient
type BOOMCastValue4ValueRecipient struct {
	Name    string `json:"name"`
	Type    string `json:"type"` // "node" or "wallet"
	Address string `json:"address"`
	Split   int    `json:"split"` // Percentage 0-100
	Fee     bool   `json:"fee,omitempty"`
}

// BOOMCastValue4Value contains Value4Value / Lightning Network config
type BOOMCastValue4Value struct {
	Type            string                         `json:"type"` // "lightning", "keysend", "amp"
	Method          string                         `json:"method"`
	SuggestedAmount int                            `json:"suggested_amount,omitempty"`
	Recipients      []BOOMCastValue4ValueRecipient `json:"recipients"`
}

// ============================================================================
// ENHANCED CONTENT TYPES
// ============================================================================

// BOOMCastClip represents a shareable clip/highlight
type BOOMCastClip struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Start       int      `json:"start"`    // Start time in seconds
	Duration    int      `json:"duration"` // Duration in seconds
	Description string   `json:"description,omitempty"`
	Thumbnail   string   `json:"thumbnail,omitempty"`
	SocialText  string   `json:"social_text,omitempty"`
	Hashtags    []string `json:"hashtags,omitempty"`
}

// BOOMCastLive represents live episode info
type BOOMCastLive struct {
	Status             string `json:"status"` // "scheduled", "live", "ended"
	StartTime          string `json:"start_time"`
	EndTime            string `json:"end_time,omitempty"`
	StreamURL          string `json:"stream_url,omitempty"`
	ChatURL            string `json:"chat_url,omitempty"`
	RecordingAvailable bool   `json:"recording_available,omitempty"`
}

// BOOMCastTierPrice represents tier pricing
type BOOMCastTierPrice struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	Period   string  `json:"period"` // "month", "year", "one-time"
}

// BOOMCastTier represents a subscriber tier.
//
// Price is interface{} rather than *BOOMCastTierPrice because real BOOMCast feeds use
// two shapes interchangeably: a structured object {amount,currency,period} AND a bare
// numeric amount with sibling "currency"/"period" fields (see
// pact/fixtures/boomcast/extended-features.json). The JS reference (src/boomcast.ts)
// treats tiers as opaque pass-through, so Go must accept either shape and round-trip it
// verbatim instead of forcing a struct and failing with
// "cannot unmarshal number into ... BOOMCastTierPrice".
type BOOMCastTier struct {
	ID          string      `json:"id"`
	Name        string      `json:"name,omitempty"`
	Level       int         `json:"level,omitempty"`
	Description string      `json:"description,omitempty"`
	Price       interface{} `json:"price,omitempty"`
	Currency    string      `json:"currency,omitempty"`
	Period      string      `json:"period,omitempty"`
}

// BOOMCastRelated represents related content
type BOOMCastRelated struct {
	Type        string `json:"type"` // "previous", "next", "series", "related", "crossover"
	EpisodeID   string `json:"episode_id,omitempty"`
	ExternalURL string `json:"external_url,omitempty"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

// BOOMCastTrack represents music/track info
type BOOMCastTrack struct {
	Title        string `json:"title"`
	Artist       string `json:"artist"`
	Album        string `json:"album,omitempty"`
	Start        int    `json:"start"`
	Duration     int    `json:"duration"`
	ISRC         string `json:"isrc,omitempty"`
	SpotifyID    string `json:"spotify_id,omitempty"`
	AppleMusicID string `json:"apple_music_id,omitempty"`
	YouTubeID    string `json:"youtube_id,omitempty"`
	License      string `json:"license,omitempty"`
	Link         string `json:"link,omitempty"`
}

// BOOMCastInteractiveData contains interactive content data
type BOOMCastInteractiveData struct {
	Question      string   `json:"question,omitempty"`
	Options       []string `json:"options,omitempty"`
	ResultsURL    string   `json:"results_url,omitempty"`
	SubmissionURL string   `json:"submission_url,omitempty"`
	URL           string   `json:"url,omitempty"`
	ButtonText    string   `json:"button_text,omitempty"`
}

// BOOMCastInteractive represents interactive content markers
type BOOMCastInteractive struct {
	Type     string                   `json:"type"` // "poll", "qa", "quiz", "link", "cta"
	Start    int                      `json:"start"`
	Duration int                      `json:"duration,omitempty"`
	Title    string                   `json:"title"`
	Data     *BOOMCastInteractiveData `json:"data,omitempty"`
}

// BOOMCastLanguageAlt represents language alternatives
type BOOMCastLanguageAlt struct {
	Language      string `json:"language"`
	AudioURL      string `json:"audio_url"`
	TranscriptURL string `json:"transcript_url,omitempty"`
}

// BOOMCastAccessibility contains accessibility features
type BOOMCastAccessibility struct {
	AudioDescription    bool                  `json:"audio_description,omitempty"`
	AudioDescriptionURL string                `json:"audio_description_url,omitempty"`
	SignLanguageVideo   string                `json:"sign_language_video,omitempty"`
	TranscriptURL       string                `json:"transcript_url,omitempty"`
	ClosedCaptions      bool                  `json:"closed_captions,omitempty"`
	LanguageAlternatives []BOOMCastLanguageAlt `json:"language_alternatives,omitempty"`
}

// BOOMCastReleaseWindow represents release timing
type BOOMCastReleaseWindow struct {
	EmbargoUntil      string `json:"embargo_until,omitempty"`
	ExclusiveUntil    string `json:"exclusive_until,omitempty"`
	ExclusivePlatform string `json:"exclusive_platform,omitempty"`
}

// BOOMCastDistribution contains distribution preferences
type BOOMCastDistribution struct {
	GeoAllow        []string               `json:"geo_allow,omitempty"`
	GeoBlock        []string               `json:"geo_block,omitempty"`
	ReleaseWindow   *BOOMCastReleaseWindow `json:"release_window,omitempty"`
	AgeRating       string                 `json:"age_rating,omitempty"`
	ContentWarnings []string               `json:"content_warnings,omitempty"`
}

// BOOMCastPromo represents cross-promotion
type BOOMCastPromo struct {
	Type        string `json:"type"` // "recommendation", "network", "crossover", "ad"
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	FeedURL     string `json:"feed_url,omitempty"`
	Website     string `json:"website,omitempty"`
	Artwork     string `json:"artwork,omitempty"`
	PromoCode   string `json:"promo_code,omitempty"`
}

// ============================================================================
// CORE TYPES
// ============================================================================

// BOOMCastImage represents an image
type BOOMCastImage struct {
	URL    string `json:"url"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	Alt    string `json:"alt,omitempty"`
}

// BOOMCastCategory represents a podcast category
type BOOMCastCategory struct {
	Primary string `json:"primary"`
	Sub     string `json:"sub,omitempty"`
}

// BOOMCastOwner represents feed owner
type BOOMCastOwner struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// BOOMCastFunding represents funding info
type BOOMCastFunding struct {
	URL  string `json:"url"`
	Text string `json:"text"`
}

// BOOMCastLicense represents license info
type BOOMCastLicense struct {
	URL  string `json:"url"`
	Type string `json:"type"`
}

// BOOMCastEnclosureVideo represents video info
type BOOMCastEnclosureVideo struct {
	Width  int `json:"width"`
	Height int `json:"height"`
	FPS    int `json:"fps,omitempty"`
}

// BOOMCastEnclosureVariant represents stream variant
type BOOMCastEnclosureVariant struct {
	Bitrate    int    `json:"bitrate"`
	Codecs     string `json:"codecs,omitempty"`
	Resolution string `json:"resolution,omitempty"`
}

// BOOMCastEnclosure represents media enclosure
type BOOMCastEnclosure struct {
	Type      string                     `json:"type"`
	URL       string                     `json:"url"`
	Length    int64                      `json:"length,omitempty"`
	Bitrate   int                        `json:"bitrate,omitempty"`
	Default   bool                       `json:"default,omitempty"`
	Streaming string                     `json:"streaming,omitempty"` // "hls" or "dash"
	Variants  []BOOMCastEnclosureVariant `json:"variants,omitempty"`
	Video     *BOOMCastEnclosureVideo    `json:"video,omitempty"`
	Language  string                     `json:"language,omitempty"`
	Label     string                     `json:"label,omitempty"`
}

// BOOMCastChapterLocation represents chapter location
type BOOMCastChapterLocation struct {
	Name string `json:"name"`
	Geo  string `json:"geo,omitempty"`
}

// BOOMCastChapter represents a chapter
type BOOMCastChapter struct {
	Start    int                      `json:"start"`
	Title    string                   `json:"title"`
	Image    string                   `json:"image,omitempty"`
	URL      string                   `json:"url,omitempty"`
	Location *BOOMCastChapterLocation `json:"location,omitempty"`
	TOC      *bool                    `json:"toc,omitempty"`
}

// BOOMCastTranscriptWord represents word-level timing
type BOOMCastTranscriptWord struct {
	Word       string  `json:"word"`
	Start      float64 `json:"start"`
	End        float64 `json:"end"`
	Confidence float64 `json:"confidence,omitempty"`
}

// BOOMCastTranscriptSegment represents a transcript segment
type BOOMCastTranscriptSegment struct {
	Speaker  string                   `json:"speaker,omitempty"`
	Start    float64                  `json:"start"`
	End      float64                  `json:"end"`
	Text     string                   `json:"text"`
	Words    []BOOMCastTranscriptWord `json:"words,omitempty"`
	Language string                   `json:"language,omitempty"`
}

// BOOMCastTranscriptSpeaker represents a speaker
type BOOMCastTranscriptSpeaker struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Role  string `json:"role,omitempty"`
	URL   string `json:"url,omitempty"`
	Image string `json:"image,omitempty"`
}

// BOOMCastTranscript represents a transcript
type BOOMCastTranscript struct {
	Language      string                      `json:"language"`
	Segments      []BOOMCastTranscriptSegment `json:"segments"`
	Speakers      []BOOMCastTranscriptSpeaker `json:"speakers,omitempty"`
	AutoGenerated bool                        `json:"auto_generated,omitempty"`
	Editor        string                      `json:"editor,omitempty"`
}

// BOOMCastPerson represents a person
type BOOMCastPerson struct {
	Name   string          `json:"name"`
	Role   string          `json:"role,omitempty"`
	URL    string          `json:"url,omitempty"`
	Image  string          `json:"image,omitempty"`
	Social *BOOMCastSocial `json:"social,omitempty"`
}

// BOOMCastLocation represents a location
type BOOMCastLocation struct {
	Name string `json:"name"`
	Geo  string `json:"geo,omitempty"`
	OSM  string `json:"osm,omitempty"`
}

// BOOMCastSoundbite represents a soundbite
type BOOMCastSoundbite struct {
	Start    int    `json:"start"`
	Duration int    `json:"duration"`
	Title    string `json:"title,omitempty"`
}

// BOOMCastAdMarker represents an ad marker
type BOOMCastAdMarker struct {
	Type        string   `json:"type"` // "preroll", "midroll", "postroll"
	Position    int      `json:"position"`
	Duration    int      `json:"duration"`
	SkipAfter   int      `json:"skip_after,omitempty"`
	VASTURL     string   `json:"vast_url,omitempty"`
	Categories  []string `json:"categories,omitempty"`
	FallbackURL string   `json:"fallback_url,omitempty"`
}

// BOOMCastEpisode represents a podcast episode
type BOOMCastEpisode struct {
	// Required
	ID          string              `json:"id"`
	GUID        string              `json:"guid"`
	Title       string              `json:"title"`
	PublishedAt string              `json:"published_at"`
	Duration    int                 `json:"duration"`
	Enclosures  []BOOMCastEnclosure `json:"enclosures"`

	// Basic metadata
	Description string         `json:"description,omitempty"`
	ContentHTML string         `json:"content_html,omitempty"`
	Explicit    bool           `json:"explicit,omitempty"`
	EpisodeType string         `json:"episode_type,omitempty"` // "full", "trailer", "bonus"
	Season      int            `json:"season,omitempty"`
	Episode     int            `json:"episode,omitempty"`
	Image       *BOOMCastImage `json:"image,omitempty"`

	// Enhanced features
	Chapters   []BOOMCastChapter   `json:"chapters,omitempty"`
	Transcript *BOOMCastTranscript `json:"transcript,omitempty"`
	Persons    []BOOMCastPerson    `json:"persons,omitempty"`
	Location   *BOOMCastLocation   `json:"location,omitempty"`
	Soundbite  *BOOMCastSoundbite  `json:"soundbite,omitempty"`
	AdMarkers  []BOOMCastAdMarker  `json:"ad_markers,omitempty"`

	// New features
	Clips         []BOOMCastClip        `json:"clips,omitempty"`
	Live          *BOOMCastLive         `json:"live,omitempty"`
	Tier          string                `json:"tier,omitempty"`
	Related       []BOOMCastRelated     `json:"related,omitempty"`
	Tracks        []BOOMCastTrack       `json:"tracks,omitempty"`
	Interactive   []BOOMCastInteractive `json:"interactive,omitempty"`
	Accessibility *BOOMCastAccessibility `json:"accessibility,omitempty"`
	Distribution  *BOOMCastDistribution  `json:"distribution,omitempty"`

	// Extensions
	Extensions map[string]interface{} `json:"extensions,omitempty"`
}

// BOOMCastNetwork represents network info
type BOOMCastNetwork struct {
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
	Logo string `json:"logo,omitempty"`
}

// BOOMCastPublisher represents publisher info
type BOOMCastPublisher struct {
	Name string `json:"name"`
	URL  string `json:"url,omitempty"`
	Logo string `json:"logo,omitempty"`
}

// BOOMCastFeed represents a podcast feed
type BOOMCastFeed struct {
	// Required
	ID          string             `json:"id"`
	Title       string             `json:"title"`
	Description string             `json:"description"`
	Author      string             `json:"author"`
	Language    string             `json:"language"`
	Image       BOOMCastImage      `json:"image"`
	Categories  []BOOMCastCategory `json:"categories"`
	Explicit    bool               `json:"explicit"`
	Episodes    []BOOMCastEpisode  `json:"episodes"`

	// Basic metadata
	Link      string           `json:"link,omitempty"`
	FeedURL   string           `json:"feed_url,omitempty"`
	Copyright string           `json:"copyright,omitempty"`
	Owner     *BOOMCastOwner   `json:"owner,omitempty"`
	Type      string           `json:"type,omitempty"` // "episodic" or "serial"
	Complete  bool             `json:"complete,omitempty"`
	Block     bool             `json:"block,omitempty"`
	Funding   *BOOMCastFunding `json:"funding,omitempty"`
	License   *BOOMCastLicense `json:"license,omitempty"`
	Locked    bool             `json:"locked,omitempty"`
	GUID      string           `json:"guid,omitempty"`
	UpdatedAt string           `json:"updated_at,omitempty"`

	// Social & Platforms
	Social       *BOOMCastSocial       `json:"social,omitempty"`
	Platforms    *BOOMCastPlatforms    `json:"platforms,omitempty"`
	Monetization *BOOMCastMonetization `json:"monetization,omitempty"`
	Value4Value  *BOOMCastValue4Value  `json:"value4value,omitempty"`

	// Enhanced features
	Tiers     []BOOMCastTier   `json:"tiers,omitempty"`
	Promos    []BOOMCastPromo  `json:"promos,omitempty"`
	Persons   []BOOMCastPerson `json:"persons,omitempty"`
	Trailer   *BOOMCastEpisode `json:"trailer,omitempty"`
	Network   *BOOMCastNetwork `json:"network,omitempty"`
	Publisher *BOOMCastPublisher `json:"publisher,omitempty"`

	// Extensions
	Extensions map[string]interface{} `json:"extensions,omitempty"`
}

// BOOMCastDocument represents a BOOMCast document
type BOOMCastDocument struct {
	BOOMCast struct {
		Version string       `json:"version"`
		Feed    BOOMCastFeed `json:"feed"`
	} `json:"boomcast"`
}

// ============================================================================
// VALIDATION RESULT
// ============================================================================

// BOOMCastValidation contains validation results
type BOOMCastValidation struct {
	Valid    bool     `json:"valid"`
	Errors   []string `json:"errors"`
	Warnings []string `json:"warnings"`
}

// BOOMCastInfo contains feed information
type BOOMCastInfo struct {
	Version       string `json:"version"`
	Title         string `json:"title"`
	Author        string `json:"author"`
	EpisodeCount  int    `json:"episode_count"`
	TotalDuration int    `json:"total_duration"`
	Features      struct {
		HasChapters     bool `json:"has_chapters"`
		HasTranscripts  bool `json:"has_transcripts"`
		HasAdMarkers    bool `json:"has_ad_markers"`
		HasClips        bool `json:"has_clips"`
		HasLiveEpisodes bool `json:"has_live_episodes"`
		HasTiers        bool `json:"has_tiers"`
		HasValue4Value  bool `json:"has_value4value"`
		HasSocial       bool `json:"has_social"`
		HasPlatforms    bool `json:"has_platforms"`
		HasExtensions   bool `json:"has_extensions"`
	} `json:"features"`
	Extensions []string `json:"extensions"`
}

// BOOMCastSizeComparison contains size comparison results
type BOOMCastSizeComparison struct {
	RSSSize        int    `json:"rss_size"`
	BOOMCastSize   int    `json:"boomcast_size"`
	Savings        int    `json:"savings"`
	SavingsPercent int    `json:"savings_percent"`
}

// ============================================================================
// FUNCTIONS
// ============================================================================

// generateID generates a unique ID
func generateID() string {
	return fmt.Sprintf("bc-%d-%s", time.Now().UnixNano()/1000000, randomString(9))
}

func randomString(n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = letters[time.Now().UnixNano()%int64(len(letters))]
		time.Sleep(1) // Ensure different values
	}
	return string(b)
}

// CreateBOOMCast creates a new BOOMCast document
func CreateBOOMCast(title, author string, opts ...func(*BOOMCastFeed)) *BOOMCastDocument {
	now := time.Now().UTC().Format(time.RFC3339)

	feed := BOOMCastFeed{
		ID:          generateID(),
		Title:       title,
		Description: "",
		Author:      author,
		Language:    "en",
		Image:       BOOMCastImage{URL: ""},
		Categories:  []BOOMCastCategory{},
		Explicit:    false,
		Episodes:    []BOOMCastEpisode{},
		UpdatedAt:   now,
	}

	// Apply options
	for _, opt := range opts {
		opt(&feed)
	}

	doc := &BOOMCastDocument{}
	doc.BOOMCast.Version = BOOMCastVersion
	doc.BOOMCast.Feed = feed

	return doc
}

// EncodeBOOMCast encodes a BOOMCast document to BOOM binary
func EncodeBOOMCast(doc *BOOMCastDocument) ([]byte, error) {
	// Convert to map for BOOM encoding
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal BOOMCast: %w", err)
	}

	// ParseJSON, not json.Unmarshal: the latter yields map[string]interface{},
	// whose iteration order Go randomises, so boomcast-encode produced a
	// different byte sequence on every run. Reading the marshalled document
	// back with ParseJSON keeps the struct's declared field order on the wire.
	value, err := ParseJSON(data)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal BOOMCast: %w", err)
	}

	return Encode(value)
}

// DecodeBOOMCast decodes BOOM binary to a BOOMCast document
func DecodeBOOMCast(data []byte) (*BOOMCastDocument, error) {
	value, err := Decode(data)
	if err != nil {
		return nil, fmt.Errorf("failed to decode BOOM: %w", err)
	}

	jsonData, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal decoded value: %w", err)
	}

	var doc BOOMCastDocument
	if err := json.Unmarshal(jsonData, &doc); err != nil {
		return nil, fmt.Errorf("failed to unmarshal BOOMCast: %w", err)
	}

	if doc.BOOMCast.Version == "" {
		return nil, fmt.Errorf("invalid BOOMCast format: missing version")
	}

	return &doc, nil
}

// RSS parsing structures
type rssChannel struct {
	XMLName       xml.Name   `xml:"channel"`
	Title         string     `xml:"title"`
	Description   string     `xml:"description"`
	Link          string     `xml:"link"`
	Language      string     `xml:"language"`
	Copyright     string     `xml:"copyright"`
	Author        string     `xml:"author"`
	ItunesAuthor  string     `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd author"`
	ItunesImage   rssImage   `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd image"`
	ItunesExplicit string    `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd explicit"`
	ItunesOwner   rssOwner   `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd owner"`
	Items         []rssItem  `xml:"item"`
}

type rssImage struct {
	Href string `xml:"href,attr"`
}

type rssOwner struct {
	Name  string `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd name"`
	Email string `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd email"`
}

type rssItem struct {
	Title       string       `xml:"title"`
	Description string       `xml:"description"`
	GUID        string       `xml:"guid"`
	PubDate     string       `xml:"pubDate"`
	Duration    string       `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd duration"`
	Explicit    string       `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd explicit"`
	EpisodeType string       `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd episodeType"`
	// Season/Episode/Length are read as TEXT and parsed leniently: with an int
	// field, ONE malformed value fails xml.Unmarshal for the WHOLE feed. A real
	// feed (feed.theskepticsguide.org) carries a URL in enclosure length=.
	Season      string       `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd season"`
	Episode     string       `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd episode"`
	ItunesImage rssImage     `xml:"http://www.itunes.com/dtds/podcast-1.0.dtd image"`
	Enclosure   rssEnclosure `xml:"enclosure"`
}

type rssEnclosure struct {
	URL    string `xml:"url,attr"`
	Type   string `xml:"type,attr"`
	Length string `xml:"length,attr"`
}

type rssFeed struct {
	XMLName xml.Name   `xml:"rss"`
	Channel rssChannel `xml:"channel"`
}

// lenientInt parses a feed integer; empty or non-integer text yields 0, which
// every caller already treats as "absent" (omitempty / > 0 checks).
func lenientInt(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// parseDuration parses iTunes duration format (HH:MM:SS, MM:SS, or seconds)
func parseDuration(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}

	// Check if it's just seconds
	if !strings.Contains(s, ":") {
		sec, _ := strconv.Atoi(s)
		return sec
	}

	parts := strings.Split(s, ":")
	var duration int

	switch len(parts) {
	case 2: // MM:SS
		min, _ := strconv.Atoi(parts[0])
		sec, _ := strconv.Atoi(parts[1])
		duration = min*60 + sec
	case 3: // HH:MM:SS
		hr, _ := strconv.Atoi(parts[0])
		min, _ := strconv.Atoi(parts[1])
		sec, _ := strconv.Atoi(parts[2])
		duration = hr*3600 + min*60 + sec
	}

	return duration
}

// FromRSS parses RSS/XML to BOOMCast format
// bareAmpersand matches an '&' that does NOT start a character or entity reference.
// Real feeds ship them unescaped (e.g. "A&R" in podcasts.townsquaredigital.com's
// xxl_debates feed); a strict XML parser rejects the whole feed. Go has no lookahead,
// so the match captures the reference (if any) and replaceBareAmpersands keeps it.
var bareAmpersand = regexp.MustCompile(`&(#[0-9]+;|#[xX][0-9a-fA-F]+;|[A-Za-z_][A-Za-z0-9._-]*;)?`)

// replaceBareAmpersands escapes every '&' that is not already a reference.
func replaceBareAmpersands(s string) string {
	return bareAmpersand.ReplaceAllStringFunc(s, func(m string) string {
		if m == "&" {
			return "&amp;"
		}
		return m
	})
}

// rssCharsetReader lets encoding/xml read feeds that DECLARE a single-byte charset.
// encoding/xml only knows UTF-8 and refuses e.g. `encoding="iso-8859-1"` outright
// (real www.simpletoremember.com judaism feed). Input that is already valid UTF-8 is
// passed through unchanged - the declaration is stale, which is how the JS and Python
// readers treat it - otherwise ISO-8859-1 bytes are transcoded (Windows-1252's
// 0x80-0x9F block is mapped too, as browsers do for a latin-1 label).
func rssCharsetReader(label string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1", "l1", "us-ascii", "ascii", "windows-1252", "cp1252":
	default:
		return nil, fmt.Errorf("unsupported XML charset %q", label)
	}
	raw, err := io.ReadAll(input)
	if err != nil {
		return nil, err
	}
	if utf8.Valid(raw) {
		return bytes.NewReader(raw), nil
	}
	var b strings.Builder
	b.Grow(len(raw) * 2)
	for _, c := range raw {
		if c >= 0x80 && c <= 0x9F {
			if r := cp1252High[c-0x80]; r != 0 {
				b.WriteRune(r)
				continue
			}
		}
		b.WriteRune(rune(c))
	}
	return strings.NewReader(b.String()), nil
}

// Windows-1252 0x80-0x9F (0 = undefined, kept as the C1 control code point).
var cp1252High = [32]rune{
	0x20AC, 0, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, 0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0, 0x017D, 0,
	0, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, 0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0, 0x017E, 0x0178,
}

func decodeRSS(xmlContent string) (rssFeed, error) {
	var feed rssFeed
	d := xml.NewDecoder(strings.NewReader(xmlContent))
	d.CharsetReader = rssCharsetReader
	err := d.Decode(&feed)
	return feed, err
}

// parseRSSFeed parses strictly first; only a feed that FAILS is retried with bare
// ampersands escaped, so every well-formed feed parses exactly as before.
func parseRSSFeed(xmlContent string) (rssFeed, error) {
	feed, err := decodeRSS(xmlContent)
	if err == nil {
		return feed, nil
	}
	if repaired := replaceBareAmpersands(xmlContent); repaired != xmlContent {
		if f2, err2 := decodeRSS(repaired); err2 == nil {
			return f2, nil
		}
	}
	return feed, err
}

func FromRSS(xmlContent string) (*BOOMCastDocument, error) {
	feed, err := parseRSSFeed(xmlContent)
	if err != nil {
		return nil, fmt.Errorf("failed to parse RSS: %w", err)
	}

	channel := feed.Channel
	author := channel.ItunesAuthor
	if author == "" {
		author = channel.Author
	}

	explicit := strings.ToLower(channel.ItunesExplicit) == "true" ||
		strings.ToLower(channel.ItunesExplicit) == "yes"

	doc := CreateBOOMCast(channel.Title, author)
	doc.BOOMCast.Feed.Description = channel.Description
	doc.BOOMCast.Feed.Language = channel.Language
	if doc.BOOMCast.Feed.Language == "" {
		doc.BOOMCast.Feed.Language = "en"
	}
	doc.BOOMCast.Feed.Link = channel.Link
	doc.BOOMCast.Feed.Copyright = channel.Copyright
	doc.BOOMCast.Feed.Explicit = explicit

	if channel.ItunesImage.Href != "" {
		doc.BOOMCast.Feed.Image = BOOMCastImage{URL: channel.ItunesImage.Href}
	}

	if channel.ItunesOwner.Name != "" || channel.ItunesOwner.Email != "" {
		doc.BOOMCast.Feed.Owner = &BOOMCastOwner{
			Name:  channel.ItunesOwner.Name,
			Email: channel.ItunesOwner.Email,
		}
	}

	// Parse episodes
	for i, item := range channel.Items {
		guid := item.GUID
		if guid == "" {
			guid = generateID()
		}

		pubDate := item.PubDate
		publishedAt := time.Now().UTC().Format(time.RFC3339)
		if pubDate != "" {
			// Try parsing RFC1123 format (common in RSS)
			if t, err := time.Parse(time.RFC1123, pubDate); err == nil {
				publishedAt = t.UTC().Format(time.RFC3339)
			} else if t, err := time.Parse(time.RFC1123Z, pubDate); err == nil {
				publishedAt = t.UTC().Format(time.RFC3339)
			}
		}

		epExplicit := strings.ToLower(item.Explicit) == "true" ||
			strings.ToLower(item.Explicit) == "yes"

		episodeType := item.EpisodeType
		if episodeType == "" {
			episodeType = "full"
		}

		episode := BOOMCastEpisode{
			ID:          fmt.Sprintf("ep-%d", i+1),
			GUID:        guid,
			Title:       item.Title,
			Description: item.Description,
			PublishedAt: publishedAt,
			Duration:    parseDuration(item.Duration),
			Explicit:    epExplicit,
			EpisodeType: episodeType,
			Enclosures:  []BOOMCastEnclosure{},
		}

		if n := lenientInt(item.Season); n > 0 {
			episode.Season = int(n)
		}
		if n := lenientInt(item.Episode); n > 0 {
			episode.Episode = int(n)
		}

		if item.ItunesImage.Href != "" {
			episode.Image = &BOOMCastImage{URL: item.ItunesImage.Href}
		}

		if item.Enclosure.URL != "" {
			enclosure := BOOMCastEnclosure{
				URL:     item.Enclosure.URL,
				Type:    item.Enclosure.Type,
				Length:  lenientInt(item.Enclosure.Length),
				Default: true,
			}
			if enclosure.Type == "" {
				enclosure.Type = "audio/mpeg"
			}
			episode.Enclosures = append(episode.Enclosures, enclosure)
		}

		doc.BOOMCast.Feed.Episodes = append(doc.BOOMCast.Feed.Episodes, episode)
	}

	return doc, nil
}

// ToRSS converts BOOMCast to RSS/XML format
func ToRSS(doc *BOOMCastDocument) string {
	feed := doc.BOOMCast.Feed

	escapeXML := func(s string) string {
		s = strings.ReplaceAll(s, "&", "&amp;")
		s = strings.ReplaceAll(s, "<", "&lt;")
		s = strings.ReplaceAll(s, ">", "&gt;")
		s = strings.ReplaceAll(s, "\"", "&quot;")
		s = strings.ReplaceAll(s, "'", "&#39;")
		return s
	}

	cdata := func(s string) string {
		return fmt.Sprintf("<![CDATA[%s]]>", s)
	}

	formatDuration := func(seconds int) string {
		h := seconds / 3600
		m := (seconds % 3600) / 60
		s := seconds % 60
		if h > 0 {
			return fmt.Sprintf("%d:%02d:%02d", h, m, s)
		}
		return fmt.Sprintf("%d:%02d", m, s)
	}

	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"
  xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd"
  xmlns:content="http://purl.org/rss/1.0/modules/content/"
  xmlns:atom="http://www.w3.org/2005/Atom"
  xmlns:podcast="https://podcastindex.org/namespace/1.0">
<channel>
`)
	sb.WriteString(fmt.Sprintf("  <title>%s</title>\n", cdata(feed.Title)))
	sb.WriteString(fmt.Sprintf("  <description>%s</description>\n", cdata(feed.Description)))
	sb.WriteString(fmt.Sprintf("  <language>%s</language>\n", feed.Language))
	sb.WriteString(fmt.Sprintf("  <itunes:author>%s</itunes:author>\n", escapeXML(feed.Author)))
	sb.WriteString(fmt.Sprintf("  <itunes:explicit>%v</itunes:explicit>\n", feed.Explicit))

	if feed.Link != "" {
		sb.WriteString(fmt.Sprintf("  <link>%s</link>\n", escapeXML(feed.Link)))
	}

	if feed.FeedURL != "" {
		sb.WriteString(fmt.Sprintf("  <atom:link href=\"%s\" rel=\"self\" type=\"application/rss+xml\"/>\n", escapeXML(feed.FeedURL)))
	}

	if feed.Copyright != "" {
		sb.WriteString(fmt.Sprintf("  <copyright>%s</copyright>\n", escapeXML(feed.Copyright)))
	}

	if feed.Image.URL != "" {
		sb.WriteString(fmt.Sprintf("  <itunes:image href=\"%s\"/>\n", escapeXML(feed.Image.URL)))
		sb.WriteString(fmt.Sprintf("  <image>\n    <url>%s</url>\n    <title>%s</title>\n    <link>%s</link>\n  </image>\n",
			escapeXML(feed.Image.URL), cdata(feed.Title), escapeXML(feed.Link)))
	}

	if feed.Owner != nil {
		sb.WriteString(fmt.Sprintf("  <itunes:owner>\n    <itunes:name>%s</itunes:name>\n    <itunes:email>%s</itunes:email>\n  </itunes:owner>\n",
			escapeXML(feed.Owner.Name), escapeXML(feed.Owner.Email)))
	}

	for _, cat := range feed.Categories {
		if cat.Sub != "" {
			sb.WriteString(fmt.Sprintf("  <itunes:category text=\"%s\">\n    <itunes:category text=\"%s\"/>\n  </itunes:category>\n",
				escapeXML(cat.Primary), escapeXML(cat.Sub)))
		} else {
			sb.WriteString(fmt.Sprintf("  <itunes:category text=\"%s\"/>\n", escapeXML(cat.Primary)))
		}
	}

	if feed.Type != "" {
		sb.WriteString(fmt.Sprintf("  <itunes:type>%s</itunes:type>\n", feed.Type))
	}

	if feed.Complete {
		sb.WriteString("  <itunes:complete>Yes</itunes:complete>\n")
	}

	if feed.Block {
		sb.WriteString("  <itunes:block>Yes</itunes:block>\n")
	}

	// Episodes
	for _, ep := range feed.Episodes {
		sb.WriteString("  <item>\n")
		sb.WriteString(fmt.Sprintf("    <title>%s</title>\n", cdata(ep.Title)))
		sb.WriteString(fmt.Sprintf("    <guid isPermaLink=\"false\">%s</guid>\n", escapeXML(ep.GUID)))

		if t, err := time.Parse(time.RFC3339, ep.PublishedAt); err == nil {
			sb.WriteString(fmt.Sprintf("    <pubDate>%s</pubDate>\n", t.Format(time.RFC1123)))
		}

		if ep.Description != "" {
			sb.WriteString(fmt.Sprintf("    <description>%s</description>\n", cdata(ep.Description)))
		}

		if ep.ContentHTML != "" {
			sb.WriteString(fmt.Sprintf("    <content:encoded>%s</content:encoded>\n", cdata(ep.ContentHTML)))
		}

		sb.WriteString(fmt.Sprintf("    <itunes:duration>%s</itunes:duration>\n", formatDuration(ep.Duration)))
		sb.WriteString(fmt.Sprintf("    <itunes:explicit>%v</itunes:explicit>\n", ep.Explicit))

		if ep.EpisodeType != "" {
			sb.WriteString(fmt.Sprintf("    <itunes:episodeType>%s</itunes:episodeType>\n", ep.EpisodeType))
		}

		if ep.Season > 0 {
			sb.WriteString(fmt.Sprintf("    <itunes:season>%d</itunes:season>\n", ep.Season))
		}

		if ep.Episode > 0 {
			sb.WriteString(fmt.Sprintf("    <itunes:episode>%d</itunes:episode>\n", ep.Episode))
		}

		if ep.Image != nil && ep.Image.URL != "" {
			sb.WriteString(fmt.Sprintf("    <itunes:image href=\"%s\"/>\n", escapeXML(ep.Image.URL)))
		}

		// Default enclosure
		for _, enc := range ep.Enclosures {
			if enc.Default || len(ep.Enclosures) == 1 {
				sb.WriteString(fmt.Sprintf("    <enclosure url=\"%s\" type=\"%s\" length=\"%d\"/>\n",
					escapeXML(enc.URL), enc.Type, enc.Length))
				break
			}
		}

		sb.WriteString("  </item>\n")
	}

	sb.WriteString("</channel>\n</rss>")

	return sb.String()
}

// ValidateBOOMCast validates a BOOMCast document
func ValidateBOOMCast(doc *BOOMCastDocument) *BOOMCastValidation {
	result := &BOOMCastValidation{
		Valid:    true,
		Errors:   []string{},
		Warnings: []string{},
	}

	if doc.BOOMCast.Version == "" {
		result.Errors = append(result.Errors, "Missing version")
		result.Valid = false
	}

	feed := doc.BOOMCast.Feed

	// Required fields
	if feed.Title == "" {
		result.Errors = append(result.Errors, "Missing feed.title")
		result.Valid = false
	}
	if feed.Author == "" {
		result.Errors = append(result.Errors, "Missing feed.author")
		result.Valid = false
	}
	if feed.Language == "" {
		result.Errors = append(result.Errors, "Missing feed.language")
		result.Valid = false
	}

	// Warnings for recommended fields
	if feed.Image.URL == "" {
		result.Warnings = append(result.Warnings, "Missing feed.image - recommended for podcast directories")
	}
	if feed.Description == "" {
		result.Warnings = append(result.Warnings, "Missing feed.description - recommended for discoverability")
	}
	if len(feed.Categories) == 0 {
		result.Warnings = append(result.Warnings, "No categories - recommended for podcast directories")
	}

	// Episode validation
	for i, ep := range feed.Episodes {
		if ep.ID == "" {
			result.Errors = append(result.Errors, fmt.Sprintf("Episode %d: missing id", i))
			result.Valid = false
		}
		if ep.GUID == "" {
			result.Errors = append(result.Errors, fmt.Sprintf("Episode %d: missing guid", i))
			result.Valid = false
		}
		if ep.Title == "" {
			result.Errors = append(result.Errors, fmt.Sprintf("Episode %d: missing title", i))
			result.Valid = false
		}
		if ep.PublishedAt == "" {
			result.Errors = append(result.Errors, fmt.Sprintf("Episode %d: missing published_at", i))
			result.Valid = false
		}
		if len(ep.Enclosures) == 0 {
			result.Errors = append(result.Errors, fmt.Sprintf("Episode %d: no enclosures", i))
			result.Valid = false
		}

		// Tier validation
		if ep.Tier != "" && len(feed.Tiers) > 0 {
			tierExists := false
			for _, t := range feed.Tiers {
				if t.ID == ep.Tier {
					tierExists = true
					break
				}
			}
			if !tierExists {
				result.Warnings = append(result.Warnings, fmt.Sprintf("Episode %d: references unknown tier \"%s\"", i, ep.Tier))
			}
		}
	}

	// Extension validation
	if feed.Extensions != nil {
		for namespace, data := range feed.Extensions {
			if _, ok := data.(map[string]interface{}); !ok {
				result.Warnings = append(result.Warnings, fmt.Sprintf("Extension \"%s\": should be an object", namespace))
			}
		}
	}

	return result
}

// GetBOOMCastInfo returns information about a BOOMCast document
func GetBOOMCastInfo(doc *BOOMCastDocument) *BOOMCastInfo {
	feed := doc.BOOMCast.Feed

	totalDuration := 0
	hasChapters := false
	hasTranscripts := false
	hasAdMarkers := false
	hasClips := false
	hasLiveEpisodes := false

	for _, ep := range feed.Episodes {
		totalDuration += ep.Duration
		if len(ep.Chapters) > 0 {
			hasChapters = true
		}
		if ep.Transcript != nil {
			hasTranscripts = true
		}
		if len(ep.AdMarkers) > 0 {
			hasAdMarkers = true
		}
		if len(ep.Clips) > 0 {
			hasClips = true
		}
		if ep.Live != nil {
			hasLiveEpisodes = true
		}
	}

	extensions := []string{}
	if feed.Extensions != nil {
		for k := range feed.Extensions {
			extensions = append(extensions, k)
		}
	}

	info := &BOOMCastInfo{
		Version:       doc.BOOMCast.Version,
		Title:         feed.Title,
		Author:        feed.Author,
		EpisodeCount:  len(feed.Episodes),
		TotalDuration: totalDuration,
		Extensions:    extensions,
	}

	info.Features.HasChapters = hasChapters
	info.Features.HasTranscripts = hasTranscripts
	info.Features.HasAdMarkers = hasAdMarkers
	info.Features.HasClips = hasClips
	info.Features.HasLiveEpisodes = hasLiveEpisodes
	info.Features.HasTiers = len(feed.Tiers) > 0
	info.Features.HasValue4Value = feed.Value4Value != nil
	info.Features.HasSocial = feed.Social != nil
	info.Features.HasPlatforms = feed.Platforms != nil
	info.Features.HasExtensions = len(extensions) > 0

	return info
}

// CompareBOOMCastSizes compares RSS and BOOMCast sizes
func CompareBOOMCastSizes(doc *BOOMCastDocument) (*BOOMCastSizeComparison, error) {
	rss := ToRSS(doc)
	rssSize := len(rss)

	boomcast, err := EncodeBOOMCast(doc)
	if err != nil {
		return nil, err
	}
	boomcastSize := len(boomcast)

	savings := rssSize - boomcastSize
	savingsPercent := 0
	if rssSize > 0 {
		savingsPercent = int(float64(savings) / float64(rssSize) * 100)
	}

	return &BOOMCastSizeComparison{
		RSSSize:        rssSize,
		BOOMCastSize:   boomcastSize,
		Savings:        savings,
		SavingsPercent: savingsPercent,
	}, nil
}

// AddBOOMCastExtension adds an extension to a feed
func AddBOOMCastExtension(doc *BOOMCastDocument, namespace string, data map[string]interface{}) {
	if doc.BOOMCast.Feed.Extensions == nil {
		doc.BOOMCast.Feed.Extensions = make(map[string]interface{})
	}
	doc.BOOMCast.Feed.Extensions[namespace] = data
}

// GetBOOMCastExtension gets extension data from a feed
func GetBOOMCastExtension(doc *BOOMCastDocument, namespace string) map[string]interface{} {
	if doc.BOOMCast.Feed.Extensions == nil {
		return nil
	}
	if ext, ok := doc.BOOMCast.Feed.Extensions[namespace].(map[string]interface{}); ok {
		return ext
	}
	return nil
}

// BOOMCastToJSON converts a BOOMCast document to JSON
func BOOMCastToJSON(doc *BOOMCastDocument) (string, error) {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// BOOMCastFromJSON parses JSON to a BOOMCast document
func BOOMCastFromJSON(jsonStr string) (*BOOMCastDocument, error) {
	var doc BOOMCastDocument
	if err := json.Unmarshal([]byte(jsonStr), &doc); err != nil {
		return nil, err
	}
	if doc.BOOMCast.Version == "" {
		return nil, fmt.Errorf("invalid BOOMCast format: missing version")
	}
	return &doc, nil
}
