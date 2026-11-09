package quantum

import "encoding/binary"

// Strategy constants (high nibble of header byte).
const (
	StrategyColumnarJSONH byte = 0x01
	StrategyJSONH         byte = 0x02
	StrategyColumnar      byte = 0x03
	StrategyCompact       byte = 0x04
	StrategyRaw           byte = 0x05
	StrategyURLDedup      byte = 0x06
	StrategySchema        byte = 0x07
	StrategyValueDedup    byte = 0x08
	StrategyNullStripped  byte = 0x09
	StrategyUltraTiny     byte = 0x0A
	StrategyArchetypeDict byte = 0x0B
	StrategyDomainDict    byte = 0x0C
	StrategyEngine        byte = 0x0D
	StrategyPatternDict   byte = 0x0E
	StrategyBWTMTF        byte = 0x0F
)

// Compressor constants (low nibble of header byte).
const (
	CompressorZSTD       byte = 0x01
	CompressorBrotli     byte = 0x02
	CompressorZSTDHtmlpp    byte = 0x03
	CompressorIntArrayPack byte = 0x05
)

// DictEntry holds a dictionary name and its file path relative to the base path.
type DictEntry struct {
	Name string
	Path string
}

// ArchetypeDicts lists the 8 archetype dictionaries by index.
var ArchetypeDicts = []DictEntry{
	{"universal", "dicts/universal_1mb.dict"},
	{"web_api", "dicts/github_mega.dict"},
	{"scientific", "dicts/earthquake_trained.dict"},
	{"social", "dicts/reddit_mega_trained.dict"},
	{"packages", "benchmarks/qjson_top100_4mb.dict"},
	{"media", "dicts/tvshow_trained.dict"},
	{"large_web", "benchmarks/qjson_top100_2mb.dict"},
	{"social_text", "dicts/reddit_text.dict"},
}

// DomainDicts lists the 90 domain dictionaries by index.
var DomainDicts = []DictEntry{
	{"reddit", "dicts/reddit_mega_2mb.dict"},             // 0
	{"github", "dicts/github_trained.dict"},               // 1
	{"government", "dicts/academic_mega_2mb.dict"},        // 2
	{"pokemon", "dicts/pokemon_mega_2mb.dict"},            // 3
	{"tvshow", "dicts/tvshow_entertainment.dict"},         // 4
	{"losers", "dicts/losers_v6_1mb.dict"},                // 5
	{"contributors", "dicts/contributors_trained.dict"},   // 6
	{"pypi", "dicts/pypi_trained.dict"},                   // 7
	{"news", "dicts/news_trained.dict"},                   // 8
	{"blockchain", "dicts/blockchain_trained.dict"},        // 9
	{"hn", "dicts/hn_trained.dict"},                       // 10
	{"web_json", "dicts/web_json_256k.dict"},              // 11
	{"mega_cover", "dicts/mega_cover_2mb.dict"},           // 12
	{"gov_catalog", "dicts/gov_catalog_trained.dict"},     // 13
	{"losers_v2", "dicts/losers_v2_trained.dict"},            // 14
	{"losers_v3", "dicts/losers_v6_512k.dict"},            // 15
	{"losers_v7", "dicts/losers_v7_1mb.dict"},             // 16
	{"losers_v7b", "dicts/losers_v7_512k.dict"},           // 17
	{"losers_v7c", "dicts/losers_v7_256k.dict"},           // 18
	{"losers_v7d", "dicts/losers_v7_128k.dict"},           // 19
	{"losers_v7e", "dicts/losers_v7_64k.dict"},            // 20
	{"losers_v7f", "dicts/losers_v7_32k.dict"},            // 21
	{"losers_v8", "dicts/losers_v8_1mb.dict"},             // 22
	{"losers_v8b", "dicts/losers_v8_512k.dict"},           // 23
	{"losers_v8c", "dicts/losers_v8_256k.dict"},           // 24
	{"losers_v8d", "dicts/losers_v8_128k.dict"},           // 25
	{"losers_v8e", "dicts/losers_v8_64k.dict"},            // 26
	{"losers_v9", "dicts/losers_v9_512k.dict"},            // 27
	{"losers_v9b", "dicts/losers_v9_256k.dict"},           // 28
	{"losers_v9c", "dicts/losers_v9_128k.dict"},           // 29
	{"losers_v9d", "dicts/losers_v9_64k.dict"},            // 30
	{"losers_v9e", "dicts/losers_v9_32k.dict"},            // 31
	{"losers_v10", "dicts/losers_v10_cover_256k.dict"},    // 32
	{"losers_v10b", "dicts/losers_v10_cover_128k.dict"},   // 33
	{"losers_v10c", "dicts/losers_v10_cover_64k.dict"},    // 34
	{"mega_v11", "dicts/losers_v11_mega_2mb.dict"},        // 35
	{"mega_v11b", "dicts/losers_v11_mega_512k.dict"},      // 36
	{"mega_v11c", "dicts/losers_v11_mega_256k.dict"},      // 37
	{"mega_v11d", "dicts/losers_v11_mega_128k.dict"},      // 38
	{"v12_cover", "dicts/losers_v12_cover_2mb.dict"},      // 39
	{"v12_coverb", "dicts/losers_v12_cover_512k.dict"},    // 40
	{"v12_coverc", "dicts/losers_v12_cover_256k.dict"},    // 41
	{"v12_coverd", "dicts/losers_v12_cover_128k.dict"},    // 42
	{"v12_train", "dicts/losers_v12_train_2mb.dict"},      // 43
	{"v12_trainb", "dicts/losers_v12_train_512k.dict"},    // 44
	{"dom_dunelm", "dicts/domain_dunelm_256k.dict"},       // 45
	{"dom_gulfnews", "dicts/domain_gulfnews_256k.dict"},   // 46
	{"dom_kitco", "dicts/domain_kitco_256k.dict"},         // 47
	{"dom_observer", "dicts/domain_observer_256k.dict"},   // 48
	{"dom_on3", "dicts/domain_on3_256k.dict"},             // 49
	{"dom_poetry", "dicts/domain_poetry_256k.dict"},       // 50
	{"dom_storm", "dicts/domain_storm_256k.dict"},         // 51
	{"dom_ushmm", "dicts/domain_ushmm_256k.dict"},         // 52
	{"v13_mega", "dicts/losers_v13_mega_2mb.dict"},        // 53
	{"v13_megab", "dicts/losers_v13_mega_512k.dict"},      // 54
	{"v13_megac", "dicts/losers_v13_mega_256k.dict"},      // 55
	{"v13_megad", "dicts/losers_v13_mega_128k.dict"},      // 56
	{"dom_basalam", "dicts/domain_basalam_com_256k.dict"},           // 57
	{"dom_citigroup", "dicts/domain_citigroup_com_256k.dict"},       // 58
	{"dom_eltiempo", "dicts/domain_eltiempo_com_256k.dict"},         // 59
	{"dom_kayak", "dicts/domain_kayak_com_256k.dict"},               // 60
	{"dom_laprovence", "dicts/domain_laprovence_com_256k.dict"},     // 61
	{"dom_linecorp", "dicts/domain_linecorp_com_256k.dict"},         // 62
	{"dom_livehindustan", "dicts/domain_livehindustan_com_256k.dict"}, // 63
	{"dom_loksatta", "dicts/domain_loksatta_com_256k.dict"},         // 64
	{"dom_newsday", "dicts/domain_newsday_com_256k.dict"},           // 65
	{"dom_nordkurier", "dicts/domain_nordkurier_de_256k.dict"},      // 66
	{"dom_ole", "dicts/domain_ole_com_ar_256k.dict"},                // 67
	{"dom_prothomalo", "dicts/domain_prothomalo_com_256k.dict"},     // 68
	{"dom_retailrocket", "dicts/domain_retailrocket_ru_256k.dict"},  // 69
	{"dom_schwaebische", "dicts/domain_schwaebische_de_256k.dict"},  // 70
	{"dom_sport_es", "dicts/domain_sport_es_256k.dict"},             // 71
	{"dom_telia", "dicts/domain_telia_com_256k.dict"},               // 72
	{"dom_smalllosers", "dicts/domain_small_losers_256k.dict"},      // 73
	{"dom_smalllosersb", "dicts/domain_small_losers_128k.dict"},     // 74
	{"dom_yadi", "dicts/domain_yadi_sk_256k.dict"},                  // 75
	{"dom_yadiv2", "dicts/domain_yadi_sk_v2_256k.dict"},             // 76
	{"dom_yadi128", "dicts/domain_yadi_sk_128k.dict"},               // 77
	{"dom_zamin", "dicts/domain_zamin_itemlist_256k.dict"},          // 78
	{"dom_zamin128", "dicts/domain_zamin_itemlist_128k.dict"},       // 79
	{"dom_origo", "dicts/domain_origo_hu_256k.dict"},                // 80
	{"dom_origo128", "dicts/domain_origo_hu_128k.dict"},             // 81
	{"dom_quintype", "dicts/domain_quintype_cms_256k.dict"},         // 82
	{"dom_quintype128", "dicts/domain_quintype_cms_128k.dict"},      // 83
	{"dom_wordpress", "dicts/domain_wordpress_256k.dict"},           // 84
	{"dom_nextjs", "dicts/domain_nextjs_256k.dict"},                 // 85
	{"dom_wpapi", "dicts/domain_wp_api_256k.dict"},                  // 86
	{"dom_thewrap", "dicts/domain_thewrap_256k.dict"},               // 87
	{"dom_oceanpdf", "dicts/domain_oceanofpdf_256k.dict"},           // 88
	{"dom_htmlpp", "dicts/domain_html_preproc_256k.dict"},           // 89
}

// StrategyName returns a human-readable name for a strategy byte.
func StrategyName(s byte) string {
	switch s {
	case 0x00:
		return "default"
	case StrategyColumnarJSONH:
		return "columnar_jsonh"
	case StrategyJSONH:
		return "jsonh"
	case StrategyColumnar:
		return "columnar"
	case StrategyCompact:
		return "compact"
	case StrategyRaw:
		return "raw"
	case StrategyURLDedup:
		return "url_dedup"
	case StrategySchema:
		return "schema"
	case StrategyValueDedup:
		return "value_dedup"
	case StrategyNullStripped:
		return "null_stripped"
	case StrategyUltraTiny:
		return "ultra_tiny"
	case StrategyArchetypeDict:
		return "archetype_dict"
	case StrategyDomainDict:
		return "domain_dict"
	case StrategyEngine:
		return "engine"
	case StrategyPatternDict:
		return "pattern_dict"
	case StrategyBWTMTF:
		return "bwt_mtf"
	default:
		return "unknown"
	}
}

// Header represents the parsed header of a V3 compressed stream.
type Header struct {
	Strategy    byte
	Compressor  byte
	ExtraByte   *byte
	EmbeddedDict []byte
	DataOffset  int
}

// ParseHeader parses the binary header from compressed data.
//
// Byte 0: strategy = (combined >> 4) & 0x0F, compressor = combined & 0x0F
// Strategies 0x0B, 0x0C, 0x0D, 0x0F: extra byte at data[1], dataOffset = 2
// Strategy 0x0E: 4-byte LE dict size at data[1:5], then dict data, then payload
// All others: dataOffset = 1
func ParseHeader(data []byte) (*Header, error) {
	if len(data) < 2 {
		return nil, wrapErr(ErrInvalidData, "compressed data too small")
	}

	combined := data[0]
	strategy := (combined >> 4) & 0x0F
	compressor := combined & 0x0F

	h := &Header{
		Strategy:   strategy,
		Compressor: compressor,
	}

	switch strategy {
	case StrategyArchetypeDict, StrategyDomainDict, StrategyEngine, StrategyBWTMTF:
		if len(data) < 3 {
			return nil, wrapErr(ErrInvalidData, "missing extra byte for strategy")
		}
		eb := data[1]
		h.ExtraByte = &eb
		h.DataOffset = 2

	case StrategyPatternDict:
		if len(data) < 6 {
			return nil, wrapErr(ErrInvalidData, "pattern-dict data too small")
		}
		dictSize := int(binary.LittleEndian.Uint32(data[1:5]))
		if len(data) < 5+dictSize+1 {
			return nil, wrapErr(ErrInvalidData, "truncated embedded dictionary")
		}
		h.EmbeddedDict = make([]byte, dictSize)
		copy(h.EmbeddedDict, data[5:5+dictSize])
		h.DataOffset = 5 + dictSize

	default:
		h.DataOffset = 1
	}

	return h, nil
}

// Encode serializes the header back to bytes.
func (h *Header) Encode() []byte {
	out := make([]byte, 0, 10)
	combined := (h.Strategy << 4) | h.Compressor
	out = append(out, combined)

	if h.ExtraByte != nil {
		out = append(out, *h.ExtraByte)
	}

	if len(h.EmbeddedDict) > 0 {
		sizeBytes := make([]byte, 4)
		binary.LittleEndian.PutUint32(sizeBytes, uint32(len(h.EmbeddedDict)))
		out = append(out, sizeBytes...)
		out = append(out, h.EmbeddedDict...)
	}

	return out
}
