package boom

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
)

func TestCreateBOOMCast(t *testing.T) {
	doc := CreateBOOMCast("My Podcast", "John Doe")

	if doc.BOOMCast.Version != BOOMCastVersion {
		t.Errorf("Expected version %s, got %s", BOOMCastVersion, doc.BOOMCast.Version)
	}
	if doc.BOOMCast.Feed.Title != "My Podcast" {
		t.Errorf("Expected title 'My Podcast', got %s", doc.BOOMCast.Feed.Title)
	}
	if doc.BOOMCast.Feed.Author != "John Doe" {
		t.Errorf("Expected author 'John Doe', got %s", doc.BOOMCast.Feed.Author)
	}
	if doc.BOOMCast.Feed.ID == "" {
		t.Error("Expected non-empty ID")
	}
	if len(doc.BOOMCast.Feed.Episodes) != 0 {
		t.Errorf("Expected empty episodes, got %d", len(doc.BOOMCast.Feed.Episodes))
	}
}

func TestCreateBOOMCastWithOptions(t *testing.T) {
	doc := CreateBOOMCast("My Podcast", "John Doe", func(f *BOOMCastFeed) {
		f.Description = "A great podcast"
		f.Link = "https://example.com"
		f.Language = "en-US"
		f.Explicit = true
	})

	if doc.BOOMCast.Feed.Description != "A great podcast" {
		t.Errorf("Expected description 'A great podcast', got %s", doc.BOOMCast.Feed.Description)
	}
	if doc.BOOMCast.Feed.Link != "https://example.com" {
		t.Errorf("Expected link 'https://example.com', got %s", doc.BOOMCast.Feed.Link)
	}
	if doc.BOOMCast.Feed.Language != "en-US" {
		t.Errorf("Expected language 'en-US', got %s", doc.BOOMCast.Feed.Language)
	}
	if !doc.BOOMCast.Feed.Explicit {
		t.Error("Expected explicit to be true")
	}
}

func TestBOOMCastEncodeDecode(t *testing.T) {
	doc := CreateBOOMCast("Test Podcast", "Tester")
	doc.BOOMCast.Feed.Description = "Test description"

	// Encode
	encoded, err := EncodeBOOMCast(doc)
	if err != nil {
		t.Fatalf("Failed to encode: %v", err)
	}
	if len(encoded) == 0 {
		t.Error("Encoded data should not be empty")
	}

	// Decode
	decoded, err := DecodeBOOMCast(encoded)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if decoded.BOOMCast.Version != doc.BOOMCast.Version {
		t.Errorf("Version mismatch: %s != %s", decoded.BOOMCast.Version, doc.BOOMCast.Version)
	}
	if decoded.BOOMCast.Feed.Title != doc.BOOMCast.Feed.Title {
		t.Errorf("Title mismatch: %s != %s", decoded.BOOMCast.Feed.Title, doc.BOOMCast.Feed.Title)
	}
	if decoded.BOOMCast.Feed.Author != doc.BOOMCast.Feed.Author {
		t.Errorf("Author mismatch: %s != %s", decoded.BOOMCast.Feed.Author, doc.BOOMCast.Feed.Author)
	}
}

func TestBOOMCastEncodeDecodeWithEpisodes(t *testing.T) {
	doc := CreateBOOMCast("Episode Test", "Host")
	doc.BOOMCast.Feed.Episodes = []BOOMCastEpisode{
		{
			ID:          "ep-1",
			GUID:        "guid-1",
			Title:       "Episode 1",
			PublishedAt: "2024-01-01T00:00:00Z",
			Duration:    3600,
			Enclosures: []BOOMCastEnclosure{
				{
					URL:     "https://example.com/ep1.mp3",
					Type:    "audio/mpeg",
					Length:  50000000,
					Default: true,
				},
			},
		},
		{
			ID:          "ep-2",
			GUID:        "guid-2",
			Title:       "Episode 2",
			PublishedAt: "2024-01-08T00:00:00Z",
			Duration:    1800,
			Enclosures: []BOOMCastEnclosure{
				{
					URL:     "https://example.com/ep2.mp3",
					Type:    "audio/mpeg",
					Length:  25000000,
					Default: true,
				},
			},
		},
	}

	encoded, err := EncodeBOOMCast(doc)
	if err != nil {
		t.Fatalf("Failed to encode: %v", err)
	}

	decoded, err := DecodeBOOMCast(encoded)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if len(decoded.BOOMCast.Feed.Episodes) != 2 {
		t.Errorf("Expected 2 episodes, got %d", len(decoded.BOOMCast.Feed.Episodes))
	}
	if decoded.BOOMCast.Feed.Episodes[0].Title != "Episode 1" {
		t.Errorf("Expected 'Episode 1', got %s", decoded.BOOMCast.Feed.Episodes[0].Title)
	}
	if decoded.BOOMCast.Feed.Episodes[1].Title != "Episode 2" {
		t.Errorf("Expected 'Episode 2', got %s", decoded.BOOMCast.Feed.Episodes[1].Title)
	}
}

func TestFromRSS(t *testing.T) {
	rss := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd">
  <channel>
    <title>Test Podcast</title>
    <description>A test podcast</description>
    <link>https://example.com</link>
    <itunes:author>Test Author</itunes:author>
    <itunes:explicit>false</itunes:explicit>
    <item>
      <title>Episode 1</title>
      <guid>ep1</guid>
      <enclosure url="https://example.com/ep1.mp3" type="audio/mpeg" length="1000000"/>
      <pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate>
      <itunes:duration>45:30</itunes:duration>
    </item>
  </channel>
</rss>`

	doc, err := FromRSS(rss)
	if err != nil {
		t.Fatalf("Failed to parse RSS: %v", err)
	}

	if doc.BOOMCast.Feed.Title != "Test Podcast" {
		t.Errorf("Expected title 'Test Podcast', got %s", doc.BOOMCast.Feed.Title)
	}
	if doc.BOOMCast.Feed.Author != "Test Author" {
		t.Errorf("Expected author 'Test Author', got %s", doc.BOOMCast.Feed.Author)
	}
	if len(doc.BOOMCast.Feed.Episodes) != 1 {
		t.Errorf("Expected 1 episode, got %d", len(doc.BOOMCast.Feed.Episodes))
	}
	if doc.BOOMCast.Feed.Episodes[0].Title != "Episode 1" {
		t.Errorf("Expected 'Episode 1', got %s", doc.BOOMCast.Feed.Episodes[0].Title)
	}
	// 45:30 = 45*60 + 30 = 2730
	if doc.BOOMCast.Feed.Episodes[0].Duration != 2730 {
		t.Errorf("Expected duration 2730, got %d", doc.BOOMCast.Feed.Episodes[0].Duration)
	}
}

func TestFromRSSWithMultipleEpisodes(t *testing.T) {
	rss := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd">
  <channel>
    <title>Multi Episode Test</title>
    <itunes:author>Host</itunes:author>
    <item>
      <title>Episode 1</title>
      <guid>ep1</guid>
      <enclosure url="https://example.com/ep1.mp3" type="audio/mpeg" length="1000000"/>
    </item>
    <item>
      <title>Episode 2</title>
      <guid>ep2</guid>
      <enclosure url="https://example.com/ep2.mp3" type="audio/mpeg" length="2000000"/>
    </item>
    <item>
      <title>Episode 3</title>
      <guid>ep3</guid>
      <enclosure url="https://example.com/ep3.mp3" type="audio/mpeg" length="3000000"/>
    </item>
  </channel>
</rss>`

	doc, err := FromRSS(rss)
	if err != nil {
		t.Fatalf("Failed to parse RSS: %v", err)
	}

	if len(doc.BOOMCast.Feed.Episodes) != 3 {
		t.Errorf("Expected 3 episodes, got %d", len(doc.BOOMCast.Feed.Episodes))
	}
}

func TestParseDuration(t *testing.T) {
	tests := []struct {
		input    string
		expected int
	}{
		{"45:30", 2730},       // MM:SS
		{"1:30:45", 5445},     // HH:MM:SS
		{"3600", 3600},        // seconds
		{"", 0},               // empty
		{"01:00:00", 3600},    // 1 hour
		{"00:01:00", 60},      // 1 minute
	}

	for _, test := range tests {
		result := parseDuration(test.input)
		if result != test.expected {
			t.Errorf("parseDuration(%q) = %d, expected %d", test.input, result, test.expected)
		}
	}
}

func TestToRSS(t *testing.T) {
	doc := CreateBOOMCast("RSS Test", "Author")
	doc.BOOMCast.Feed.Description = "Test description"
	doc.BOOMCast.Feed.Link = "https://example.com"
	doc.BOOMCast.Feed.Episodes = []BOOMCastEpisode{
		{
			ID:          "ep-1",
			GUID:        "guid-1",
			Title:       "Episode 1",
			Description: "First episode",
			PublishedAt: "2024-01-01T00:00:00Z",
			Duration:    3600,
			Enclosures: []BOOMCastEnclosure{
				{
					URL:     "https://example.com/ep1.mp3",
					Type:    "audio/mpeg",
					Length:  50000000,
					Default: true,
				},
			},
		},
	}

	rss := ToRSS(doc)

	if !strings.Contains(rss, "<?xml version") {
		t.Error("RSS should have XML declaration")
	}
	if !strings.Contains(rss, "<rss") {
		t.Error("RSS should have rss element")
	}
	if !strings.Contains(rss, "RSS Test") {
		t.Error("RSS should contain title")
	}
	if !strings.Contains(rss, "<itunes:author>Author</itunes:author>") {
		t.Error("RSS should contain author")
	}
	if !strings.Contains(rss, "Episode 1") {
		t.Error("RSS should contain episode title")
	}
}

func TestRSSRoundtrip(t *testing.T) {
	originalRSS := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd">
  <channel>
    <title>Roundtrip Test</title>
    <description>Testing roundtrip</description>
    <itunes:author>Host</itunes:author>
    <item>
      <title>Episode 1</title>
      <guid>ep1-guid</guid>
      <enclosure url="https://example.com/ep1.mp3" type="audio/mpeg" length="1000000"/>
      <itunes:duration>30:00</itunes:duration>
    </item>
  </channel>
</rss>`

	doc, err := FromRSS(originalRSS)
	if err != nil {
		t.Fatalf("Failed to parse RSS: %v", err)
	}

	generatedRSS := ToRSS(doc)

	if !strings.Contains(generatedRSS, "Roundtrip Test") {
		t.Error("Generated RSS should preserve title")
	}
	if !strings.Contains(generatedRSS, "Testing roundtrip") {
		t.Error("Generated RSS should preserve description")
	}
	if !strings.Contains(generatedRSS, "Episode 1") {
		t.Error("Generated RSS should preserve episode title")
	}
}

func TestValidateBOOMCast(t *testing.T) {
	// Valid document
	doc := CreateBOOMCast("Valid Podcast", "Author")
	doc.BOOMCast.Feed.Description = "Description"
	doc.BOOMCast.Feed.Image = BOOMCastImage{URL: "https://example.com/image.jpg"}
	doc.BOOMCast.Feed.Categories = []BOOMCastCategory{{Primary: "Technology"}}
	doc.BOOMCast.Feed.Episodes = []BOOMCastEpisode{
		{
			ID:          "ep-1",
			GUID:        "guid-1",
			Title:       "Episode 1",
			PublishedAt: "2024-01-01T00:00:00Z",
			Duration:    3600,
			Enclosures: []BOOMCastEnclosure{
				{URL: "https://example.com/ep1.mp3", Type: "audio/mpeg"},
			},
		},
	}

	result := ValidateBOOMCast(doc)
	if !result.Valid {
		t.Errorf("Expected valid document, got errors: %v", result.Errors)
	}
	if len(result.Errors) != 0 {
		t.Errorf("Expected no errors, got: %v", result.Errors)
	}
}

func TestValidateBOOMCastMissingFields(t *testing.T) {
	doc := &BOOMCastDocument{}
	doc.BOOMCast.Version = BOOMCastVersion
	// Missing title and author

	result := ValidateBOOMCast(doc)
	if result.Valid {
		t.Error("Expected invalid document")
	}
	if len(result.Errors) == 0 {
		t.Error("Expected errors for missing fields")
	}
}

func TestValidateBOOMCastEpisodeValidation(t *testing.T) {
	doc := CreateBOOMCast("Test", "Author")
	doc.BOOMCast.Feed.Episodes = []BOOMCastEpisode{
		{
			// Missing required fields
		},
	}

	result := ValidateBOOMCast(doc)
	if result.Valid {
		t.Error("Expected invalid document due to episode errors")
	}
	// Should have errors for missing id, guid, title, published_at, enclosures
	if len(result.Errors) < 4 {
		t.Errorf("Expected multiple episode errors, got: %v", result.Errors)
	}
}

func TestValidateBOOMCastTierReference(t *testing.T) {
	doc := CreateBOOMCast("Test", "Author")
	doc.BOOMCast.Feed.Tiers = []BOOMCastTier{
		{ID: "free", Name: "Free", Level: 0},
		{ID: "premium", Name: "Premium", Level: 1},
	}
	doc.BOOMCast.Feed.Episodes = []BOOMCastEpisode{
		{
			ID:          "ep-1",
			GUID:        "guid-1",
			Title:       "Episode 1",
			PublishedAt: "2024-01-01T00:00:00Z",
			Duration:    3600,
			Tier:        "nonexistent", // Invalid tier
			Enclosures: []BOOMCastEnclosure{
				{URL: "https://example.com/ep1.mp3", Type: "audio/mpeg"},
			},
		},
	}

	result := ValidateBOOMCast(doc)
	// Should have a warning about unknown tier
	hasWarning := false
	for _, w := range result.Warnings {
		if strings.Contains(w, "unknown tier") {
			hasWarning = true
			break
		}
	}
	if !hasWarning {
		t.Error("Expected warning about unknown tier reference")
	}
}

func TestGetBOOMCastInfo(t *testing.T) {
	doc := CreateBOOMCast("Info Test", "Author")
	doc.BOOMCast.Feed.Social = &BOOMCastSocial{Twitter: "@test"}
	doc.BOOMCast.Feed.Platforms = &BOOMCastPlatforms{Spotify: "abc123"}
	doc.BOOMCast.Feed.Tiers = []BOOMCastTier{{ID: "free", Name: "Free", Level: 0}}
	doc.BOOMCast.Feed.Value4Value = &BOOMCastValue4Value{Type: "lightning", Method: "keysend"}
	doc.BOOMCast.Feed.Episodes = []BOOMCastEpisode{
		{
			ID:          "ep-1",
			GUID:        "guid-1",
			Title:       "Episode 1",
			PublishedAt: "2024-01-01T00:00:00Z",
			Duration:    3600,
			Chapters:    []BOOMCastChapter{{Start: 0, Title: "Intro"}},
			Transcript:  &BOOMCastTranscript{Language: "en"},
			Enclosures:  []BOOMCastEnclosure{{URL: "https://example.com/ep1.mp3", Type: "audio/mpeg"}},
		},
		{
			ID:          "ep-2",
			GUID:        "guid-2",
			Title:       "Episode 2",
			PublishedAt: "2024-01-08T00:00:00Z",
			Duration:    1800,
			Enclosures:  []BOOMCastEnclosure{{URL: "https://example.com/ep2.mp3", Type: "audio/mpeg"}},
		},
	}

	info := GetBOOMCastInfo(doc)

	if info.EpisodeCount != 2 {
		t.Errorf("Expected 2 episodes, got %d", info.EpisodeCount)
	}
	if info.TotalDuration != 5400 {
		t.Errorf("Expected total duration 5400, got %d", info.TotalDuration)
	}
	if !info.Features.HasChapters {
		t.Error("Expected HasChapters to be true")
	}
	if !info.Features.HasTranscripts {
		t.Error("Expected HasTranscripts to be true")
	}
	if !info.Features.HasSocial {
		t.Error("Expected HasSocial to be true")
	}
	if !info.Features.HasPlatforms {
		t.Error("Expected HasPlatforms to be true")
	}
	if !info.Features.HasTiers {
		t.Error("Expected HasTiers to be true")
	}
	if !info.Features.HasValue4Value {
		t.Error("Expected HasValue4Value to be true")
	}
}

func TestCompareBOOMCastSizes(t *testing.T) {
	doc := CreateBOOMCast("Size Test", "Author")
	doc.BOOMCast.Feed.Description = "A podcast about testing size comparisons"
	doc.BOOMCast.Feed.Episodes = []BOOMCastEpisode{
		{
			ID:          "ep-1",
			GUID:        "guid-1",
			Title:       "Episode 1",
			Description: "First episode description",
			PublishedAt: "2024-01-01T00:00:00Z",
			Duration:    3600,
			Enclosures:  []BOOMCastEnclosure{{URL: "https://example.com/ep1.mp3", Type: "audio/mpeg", Length: 50000000}},
		},
		{
			ID:          "ep-2",
			GUID:        "guid-2",
			Title:       "Episode 2",
			Description: "Second episode description",
			PublishedAt: "2024-01-08T00:00:00Z",
			Duration:    1800,
			Enclosures:  []BOOMCastEnclosure{{URL: "https://example.com/ep2.mp3", Type: "audio/mpeg", Length: 25000000}},
		},
	}

	comparison, err := CompareBOOMCastSizes(doc)
	if err != nil {
		t.Fatalf("Failed to compare sizes: %v", err)
	}

	if comparison.RSSSize <= 0 {
		t.Error("RSS size should be positive")
	}
	if comparison.BOOMCastSize <= 0 {
		t.Error("BOOMCast size should be positive")
	}
	// BOOMCast should be smaller than RSS
	if comparison.BOOMCastSize >= comparison.RSSSize {
		t.Errorf("BOOMCast (%d) should be smaller than RSS (%d)", comparison.BOOMCastSize, comparison.RSSSize)
	}
	if comparison.SavingsPercent <= 0 {
		t.Error("Savings percent should be positive")
	}
}

func TestAddGetBOOMCastExtension(t *testing.T) {
	doc := CreateBOOMCast("Extension Test", "Author")

	// Add extension
	AddBOOMCastExtension(doc, "spotify", map[string]interface{}{
		"show_id": "abc123",
		"markets": []string{"US", "GB"},
	})

	// Get extension
	ext := GetBOOMCastExtension(doc, "spotify")
	if ext == nil {
		t.Fatal("Expected extension to exist")
	}
	if ext["show_id"] != "abc123" {
		t.Errorf("Expected show_id 'abc123', got %v", ext["show_id"])
	}

	// Get non-existent extension
	nonExistent := GetBOOMCastExtension(doc, "nonexistent")
	if nonExistent != nil {
		t.Error("Expected nil for non-existent extension")
	}
}

func TestBOOMCastJSONRoundtrip(t *testing.T) {
	doc := CreateBOOMCast("JSON Test", "Author")
	doc.BOOMCast.Feed.Description = "Testing JSON roundtrip"
	doc.BOOMCast.Feed.Episodes = []BOOMCastEpisode{
		{
			ID:          "ep-1",
			GUID:        "guid-1",
			Title:       "Episode 1",
			PublishedAt: "2024-01-01T00:00:00Z",
			Duration:    3600,
			Enclosures:  []BOOMCastEnclosure{{URL: "https://example.com/ep1.mp3", Type: "audio/mpeg"}},
		},
	}

	// To JSON
	jsonStr, err := BOOMCastToJSON(doc)
	if err != nil {
		t.Fatalf("Failed to convert to JSON: %v", err)
	}

	// From JSON
	parsed, err := BOOMCastFromJSON(jsonStr)
	if err != nil {
		t.Fatalf("Failed to parse JSON: %v", err)
	}

	if parsed.BOOMCast.Feed.Title != doc.BOOMCast.Feed.Title {
		t.Errorf("Title mismatch: %s != %s", parsed.BOOMCast.Feed.Title, doc.BOOMCast.Feed.Title)
	}
	if len(parsed.BOOMCast.Feed.Episodes) != 1 {
		t.Errorf("Expected 1 episode, got %d", len(parsed.BOOMCast.Feed.Episodes))
	}
}

func TestBOOMCastMIMETypes(t *testing.T) {
	if MIMETypeFeed != "application/x-boomcast" {
		t.Errorf("Expected MIME type 'application/x-boomcast', got %s", MIMETypeFeed)
	}
	if MIMETypeEpisode != "application/x-boomcast+episode" {
		t.Errorf("Expected MIME type 'application/x-boomcast+episode', got %s", MIMETypeEpisode)
	}
}

func TestBOOMCastFileExtensions(t *testing.T) {
	if FileExtFeed != ".boomcast" {
		t.Errorf("Expected extension '.boomcast', got %s", FileExtFeed)
	}
	if FileExtEpisode != ".boomep" {
		t.Errorf("Expected extension '.boomep', got %s", FileExtEpisode)
	}
}

func TestBOOMCastWithChapters(t *testing.T) {
	doc := CreateBOOMCast("Chapter Test", "Author")
	doc.BOOMCast.Feed.Episodes = []BOOMCastEpisode{
		{
			ID:          "ep-1",
			GUID:        "guid-1",
			Title:       "Episode with Chapters",
			PublishedAt: "2024-01-01T00:00:00Z",
			Duration:    3600,
			Chapters: []BOOMCastChapter{
				{Start: 0, Title: "Introduction"},
				{Start: 300, Title: "Main Topic", URL: "https://example.com/topic"},
				{Start: 1800, Title: "Conclusion"},
			},
			Enclosures: []BOOMCastEnclosure{{URL: "https://example.com/ep1.mp3", Type: "audio/mpeg"}},
		},
	}

	encoded, err := EncodeBOOMCast(doc)
	if err != nil {
		t.Fatalf("Failed to encode: %v", err)
	}

	decoded, err := DecodeBOOMCast(encoded)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	chapters := decoded.BOOMCast.Feed.Episodes[0].Chapters
	if len(chapters) != 3 {
		t.Errorf("Expected 3 chapters, got %d", len(chapters))
	}
	if chapters[1].Title != "Main Topic" {
		t.Errorf("Expected chapter title 'Main Topic', got %s", chapters[1].Title)
	}
}

func TestBOOMCastWithSocialPlatforms(t *testing.T) {
	doc := CreateBOOMCast("Social Test", "Author")
	doc.BOOMCast.Feed.Social = &BOOMCastSocial{
		Twitter:   "@mypodcast",
		Instagram: "@mypodcast",
		YouTube:   "UCxxxxxx",
	}
	doc.BOOMCast.Feed.Platforms = &BOOMCastPlatforms{
		Spotify:       "abc123",
		ApplePodcasts: "1234567890",
	}

	encoded, err := EncodeBOOMCast(doc)
	if err != nil {
		t.Fatalf("Failed to encode: %v", err)
	}

	decoded, err := DecodeBOOMCast(encoded)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if decoded.BOOMCast.Feed.Social.Twitter != "@mypodcast" {
		t.Errorf("Expected Twitter '@mypodcast', got %s", decoded.BOOMCast.Feed.Social.Twitter)
	}
	if decoded.BOOMCast.Feed.Platforms.Spotify != "abc123" {
		t.Errorf("Expected Spotify 'abc123', got %s", decoded.BOOMCast.Feed.Platforms.Spotify)
	}
}

func TestBOOMCastWithMonetization(t *testing.T) {
	doc := CreateBOOMCast("Monetization Test", "Author")
	doc.BOOMCast.Feed.Monetization = &BOOMCastMonetization{
		Patreon:      "https://patreon.com/mypodcast",
		BuyMeACoffee: "https://buymeacoffee.com/mypodcast",
	}
	doc.BOOMCast.Feed.Value4Value = &BOOMCastValue4Value{
		Type:            "lightning",
		Method:          "keysend",
		SuggestedAmount: 1000,
		Recipients: []BOOMCastValue4ValueRecipient{
			{Name: "Host", Type: "node", Address: "03abc123", Split: 90},
			{Name: "Producer", Type: "wallet", Address: "lnurl1", Split: 10},
		},
	}

	encoded, err := EncodeBOOMCast(doc)
	if err != nil {
		t.Fatalf("Failed to encode: %v", err)
	}

	decoded, err := DecodeBOOMCast(encoded)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	if decoded.BOOMCast.Feed.Monetization.Patreon != "https://patreon.com/mypodcast" {
		t.Errorf("Patreon URL mismatch")
	}
	if decoded.BOOMCast.Feed.Value4Value.SuggestedAmount != 1000 {
		t.Errorf("Expected suggested amount 1000, got %d", decoded.BOOMCast.Feed.Value4Value.SuggestedAmount)
	}
	if len(decoded.BOOMCast.Feed.Value4Value.Recipients) != 2 {
		t.Errorf("Expected 2 recipients, got %d", len(decoded.BOOMCast.Feed.Value4Value.Recipients))
	}
}

func TestBOOMCastCrossLanguageFixture(t *testing.T) {
	// Create a comprehensive fixture for cross-language testing
	doc := CreateBOOMCast("Cross-Language Test Podcast", "Test Host")
	doc.BOOMCast.Feed.Description = "A podcast for testing cross-language compatibility"
	doc.BOOMCast.Feed.Language = "en"
	doc.BOOMCast.Feed.Link = "https://example.com/podcast"
	doc.BOOMCast.Feed.Image = BOOMCastImage{URL: "https://example.com/artwork.jpg"}
	doc.BOOMCast.Feed.Categories = []BOOMCastCategory{
		{Primary: "Technology", Sub: "Tech News"},
	}
	doc.BOOMCast.Feed.Explicit = false
	doc.BOOMCast.Feed.Social = &BOOMCastSocial{
		Twitter: "@testpodcast",
		YouTube: "UCtest123",
	}
	doc.BOOMCast.Feed.Platforms = &BOOMCastPlatforms{
		Spotify:       "test123",
		ApplePodcasts: "9876543210",
	}
	doc.BOOMCast.Feed.Episodes = []BOOMCastEpisode{
		{
			ID:          "ep-001",
			GUID:        "test-guid-001",
			Title:       "Test Episode 1",
			Description: "First test episode",
			PublishedAt: "2024-01-15T08:00:00Z",
			Duration:    3600,
			EpisodeType: "full",
			Explicit:    false,
			Chapters: []BOOMCastChapter{
				{Start: 0, Title: "Introduction"},
				{Start: 600, Title: "Main Content"},
				{Start: 3000, Title: "Conclusion"},
			},
			Enclosures: []BOOMCastEnclosure{
				{
					URL:     "https://example.com/ep001.mp3",
					Type:    "audio/mpeg",
					Length:  86400000,
					Default: true,
				},
			},
		},
	}

	// Encode to BOOM binary
	encoded, err := EncodeBOOMCast(doc)
	if err != nil {
		t.Fatalf("Failed to encode: %v", err)
	}

	// Decode back
	decoded, err := DecodeBOOMCast(encoded)
	if err != nil {
		t.Fatalf("Failed to decode: %v", err)
	}

	// Verify all fields
	if decoded.BOOMCast.Version != BOOMCastVersion {
		t.Errorf("Version mismatch")
	}
	if decoded.BOOMCast.Feed.Title != "Cross-Language Test Podcast" {
		t.Errorf("Title mismatch")
	}
	if decoded.BOOMCast.Feed.Author != "Test Host" {
		t.Errorf("Author mismatch")
	}
	if decoded.BOOMCast.Feed.Social.Twitter != "@testpodcast" {
		t.Errorf("Social Twitter mismatch")
	}
	if decoded.BOOMCast.Feed.Platforms.Spotify != "test123" {
		t.Errorf("Platform Spotify mismatch")
	}
	if len(decoded.BOOMCast.Feed.Episodes) != 1 {
		t.Errorf("Episode count mismatch")
	}
	if len(decoded.BOOMCast.Feed.Episodes[0].Chapters) != 3 {
		t.Errorf("Chapter count mismatch")
	}

	// Convert to JSON for inspection
	jsonStr, err := BOOMCastToJSON(decoded)
	if err != nil {
		t.Fatalf("Failed to convert to JSON: %v", err)
	}

	// Verify JSON is valid
	var jsonCheck interface{}
	if err := json.Unmarshal([]byte(jsonStr), &jsonCheck); err != nil {
		t.Fatalf("Generated JSON is invalid: %v", err)
	}
}

// Real feed regression (test/fixtures/boomcast-real/PROVENANCE.md): one enclosure in
// feed.theskepticsguide.org carries a URL in length=. With int fields, encoding/xml
// failed the WHOLE feed ("strconv.ParseInt: parsing \"https://...\"") before 2026-11-16.
func TestFromRSSRealFeedNonIntegerEnclosureLength(t *testing.T) {
	raw, err := os.ReadFile("../../test/fixtures/boomcast-real/theskepticsguide-sgu.xml")
	if err != nil {
		t.Fatalf("real fixture missing: %v", err)
	}
	if !strings.Contains(string(raw), `length="https://`) {
		t.Fatal("fixture no longer has the non-integer length= it pins")
	}
	doc, err := FromRSS(string(raw))
	if err != nil {
		t.Fatalf("FromRSS: %v", err)
	}
	if n := len(doc.BOOMCast.Feed.Episodes); n != 1115 {
		t.Fatalf("episodes = %d, want 1115", n)
	}
	enc, err := EncodeBOOMCast(doc)
	if err != nil {
		t.Fatalf("EncodeBOOMCast: %v", err)
	}
	dec, err := DecodeBOOMCast(enc)
	if err != nil {
		t.Fatalf("DecodeBOOMCast: %v", err)
	}
	a, _ := json.Marshal(doc)
	b, _ := json.Marshal(dec)
	if string(a) != string(b) {
		t.Fatal("round trip changed the document")
	}
}

// roundTripRealFeed parses a real fixture and checks encode->decode preserves it.
func roundTripRealFeed(t *testing.T, name string) *BOOMCastDocument {
	t.Helper()
	raw, err := os.ReadFile("../../test/fixtures/boomcast-real/" + name)
	if err != nil {
		t.Fatalf("real fixture missing: %v", err)
	}
	doc, err := FromRSS(string(raw))
	if err != nil {
		t.Fatalf("FromRSS: %v", err)
	}
	enc, err := EncodeBOOMCast(doc)
	if err != nil {
		t.Fatalf("EncodeBOOMCast: %v", err)
	}
	dec, err := DecodeBOOMCast(enc)
	if err != nil {
		t.Fatalf("DecodeBOOMCast: %v", err)
	}
	a, _ := json.Marshal(doc)
	b, _ := json.Marshal(dec)
	if string(a) != string(b) {
		t.Fatal("round trip changed the document")
	}
	return doc
}

// Real feed regression (podcast-rss-heldout2): podcasts.townsquaredigital.com's
// xxl_debates feed has an unescaped '&' ("A&R"). encoding/xml rejected the whole feed
// ("XML syntax error ... invalid char") before 2026-11-16; FromRSS now retries with
// bare ampersands escaped.
func TestFromRSSRealFeedBareAmpersand(t *testing.T) {
	doc := roundTripRealFeed(t, "townsquare-xxl-debates.xml")
	if n := len(doc.BOOMCast.Feed.Episodes); n != 4 {
		t.Fatalf("episodes = %d, want 4", n)
	}
	// The repair must only touch the bare '&': a well-formed reference elsewhere in the
	// same feed (&amp; / &#...;) still decodes to its character.
	if got := replaceBareAmpersands("A&R &amp; &#43; &#x2B; &lt;"); got != "A&amp;R &amp; &#43; &#x2B; &lt;" {
		t.Fatalf("replaceBareAmpersands = %q", got)
	}
}

// Real feed regression (podcast-rss-heldout2): www.simpletoremember.com's judaism feed
// declares encoding="iso-8859-1". encoding/xml has no charset support and refused it
// ("encoding \"iso-8859-1\" declared but Decoder.CharsetReader is nil") before 2026-11-16.
func TestFromRSSRealFeedLatin1Declaration(t *testing.T) {
	doc := roundTripRealFeed(t, "simpletoremember-judaism.xml")
	if doc.BOOMCast.Feed.Title != "Judaism" {
		t.Fatalf("title = %q", doc.BOOMCast.Feed.Title)
	}
}

// The latin-1 reader must transcode real ISO-8859-1 bytes but pass valid UTF-8 through.
func TestRSSCharsetReader(t *testing.T) {
	r, err := rssCharsetReader("ISO-8859-1", strings.NewReader("caf\xe9 \x93q\x94"))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	if string(got) != "café “q”" {
		t.Fatalf("latin-1/1252 transcode = %q", got)
	}
	r, _ = rssCharsetReader("iso-8859-1", strings.NewReader("café"))
	got, _ = io.ReadAll(r)
	if string(got) != "café" {
		t.Fatalf("valid UTF-8 was altered: %q", got)
	}
	if _, err := rssCharsetReader("shift_jis", strings.NewReader("x")); err == nil {
		t.Fatal("an unsupported charset must be refused, not guessed")
	}
}
