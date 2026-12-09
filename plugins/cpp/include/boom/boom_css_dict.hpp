/**
 * BOOM CSS Static Dictionary - Auto-generated from JS source
 *
 * DO NOT EDIT MANUALLY - Run scripts/generate-css-dictionary.mjs to regenerate
 *
 * Ported from TypeScript: src/css-static-dictionary.ts
 *
 * Organization:
 * - Tier 1 (0-127): 1-byte refs, highest savings patterns
 * - Tier 2 (128+): 2-byte refs, high-frequency patterns
 * - Tier 3: Additional patterns
 */

#ifndef BOOM_CSS_DICT_HPP
#define BOOM_CSS_DICT_HPP

#include <cstddef>
#include <cstdint>
#include <cstring>
#include <string>
#include <unordered_map>
#include <vector>

namespace boom {
namespace css {

// Pattern entry with precomputed length
struct PatternEntry {
    const char* pattern;
    size_t length;
};

// =============================================================================
// TIER 1: TOP 128 PATTERNS (1-byte codes)
// =============================================================================

inline const std::vector<PatternEntry>& getTier1Dict() {
    static const std::vector<PatternEntry> dict = {
        {"var(--", 6},
        {"calc(", 5},
        {"rgba(", 5},
        {"rgb(", 4},
        {"linear-gradient(", 16},
        {"cubic-bezier(", 13},
        {"translate(", 10},
        {"translateX(", 11},
        {"translateY(", 11},
        {"translateZ(", 11},
        {"scale(", 6},
        {"rotate(", 7},
        {"url(", 4},
        {"@media (min-width:", 18},
        {"@media (max-width:", 18},
        {"@media only screen", 18},
        {"@keyframes ", 11},
        {"@supports ", 10},
        {"@font-face", 10},
        {"::before", 8},
        {"::after", 7},
        {":hover", 6},
        {":focus", 6},
        {":active", 7},
        {":not(", 5},
        {":first-child", 12},
        {":last-child", 11},
        {":nth-child(", 11},
        {"[data-", 6},
        {"background-color:", 17},
        {"margin-bottom:", 14},
        {"padding-bottom:", 15},
        {"margin-top:", 11},
        {"padding-top:", 12},
        {"margin-left:", 12},
        {"margin-right:", 13},
        {"padding-left:", 13},
        {"padding-right:", 14},
        {"font-family:", 12},
        {"font-weight:", 12},
        {"font-size:", 10},
        {"line-height:", 12},
        {"letter-spacing:", 15},
        {"text-align:", 11},
        {"text-transform:", 15},
        {"text-decoration:", 16},
        {"vertical-align:", 15},
        {"background-image:", 17},
        {"background-position:", 20},
        {"background-size:", 16},
        {"background-repeat:", 18},
        {"border-radius:", 14},
        {"border-color:", 13},
        {"border-bottom:", 14},
        {"border-top:", 11},
        {"border-left:", 12},
        {"border-right:", 13},
        {"box-shadow:", 11},
        {"max-width:", 10},
        {"max-height:", 11},
        {"min-width:", 10},
        {"min-height:", 11},
        {"transform:", 10},
        {"transition:", 11},
        {"animation-name:", 15},
        {"animation-duration:", 19},
        {"animation-timing-function:", 26},
        {"justify-content:", 16},
        {"align-items:", 12},
        {"flex-direction:", 15},
        {"flex-basis:", 11},
        {"flex-wrap:", 10},
        {"flex-grow:", 10},
        {"flex-shrink:", 12},
        {"column-gap:", 11},
        {"row-gap:", 8},
        {"grid-template-columns:", 22},
        {"grid-template-rows:", 19},
        {"overflow:", 9},
        {"overflow-x:", 11},
        {"overflow-y:", 11},
        {"visibility:", 11},
        {"z-index:", 8},
        {"opacity:", 8},
        {"cursor:", 7},
        {"pointer-events:", 15},
        {"filter:", 7},
        {"display:flex", 12},
        {"display:block", 13},
        {"display:none", 12},
        {"display:inline", 14},
        {"display:grid", 12},
        {"position:absolute", 17},
        {"position:relative", 17},
        {"position:fixed", 14},
        {"position:static", 15},
        {"flex-direction:column", 21},
        {"flex-direction:row", 18},
        {"justify-content:center", 22},
        {"justify-content:space-between", 29},
        {"justify-content:flex-start", 26},
        {"justify-content:flex-end", 24},
        {"align-items:center", 18},
        {"align-items:flex-start", 22},
        {"align-items:flex-end", 20},
        {"align-items:stretch", 19},
        {"text-align:center", 17},
        {"text-align:left", 15},
        {"text-align:right", 16},
        {"overflow:hidden", 15},
        {"overflow:auto", 13},
        {"overflow:scroll", 15},
        {"visibility:hidden", 17},
        {"visibility:visible", 18},
        {"white-space:nowrap", 18},
        {"white-space:pre", 15},
        {"cursor:pointer", 14},
        {"cursor:default", 14},
        {"background-repeat:no-repeat", 27},
        {"background-size:cover", 21},
        {"background-size:contain", 23},
        {"box-sizing:border-box", 21},
        {"width:100%", 10},
        {"height:100%", 11},
        {"opacity:0", 9},
        {"opacity:1", 9},
        {"margin:0", 8},
        {"padding:0", 9},
    };
    return dict;
}

// =============================================================================
// TIER 2: PATTERNS 128-482 (2-byte codes)
// =============================================================================

inline const std::vector<PatternEntry>& getTier2Dict() {
    static const std::vector<PatternEntry> dict = {
        {":var(--", 7},
        {"color:var(--", 12},
        {"-inline-start", 13},
        {"background-color:var(--", 23},
        {"border-inline", 13},
        {"-inline-end", 11},
        {"padding-inline", 14},
        {"margin-inline", 13},
        {"inset-inline", 12},
        {"-block-start", 12},
        {"-block-end", 10},
        {"padding-block", 13},
        {"margin-block", 12},
        {"inset-block", 11},
        {"border-block", 12},
        {"background:var(--", 17},
        {"border-color:var(--", 19},
        {"fill:var(--", 11},
        {"stroke:var(--", 13},
        {"--tw-", 5},
        {"--fds-", 6},
        {"--ig-", 5},
        {"@property", 9},
        {"backdrop-filter:", 16},
        {"gap:", 4},
        {"aspect-ratio:", 13},
        {"clip-path:", 10},
        {"object-fit:", 11},
        {"object-position:", 16},
        {"outline-offset:", 15},
        {"@container", 10},
        {"@layer", 6},
        {":is(", 4},
        {":where(", 7},
        {":has(", 5},
        {"min(", 4},
        {"max(", 4},
        {"clamp(", 6},
        {"env(", 4},
        {"scroll-padding", 14},
        {"scroll-margin", 13},
        {"overscroll-behavior:", 20},
        {"scroll-snap-type:", 17},
        {"content-visibility:", 19},
        {"contain:", 8},
        {"display:", 8},
        {"position:", 9},
        {"width:", 6},
        {"height:", 7},
        {"margin:", 7},
        {"padding:", 8},
        {"border:", 7},
        {"color:", 6},
        {"top:", 4},
        {"left:", 5},
        {"right:", 6},
        {"bottom:", 7},
        {"float:", 6},
        {"clear:", 6},
        {"content:", 8},
        {"order:", 6},
        {"flex:", 5},
        {"gap:", 4},
        {"inset:", 6},
        {"!important", 10},
        {"!important;", 11},
        {"transparent", 11},
        {"inherit", 7},
        {"initial", 7},
        {"unset", 5},
        {"none", 4},
        {"auto", 4},
        {"100%", 4},
        {"50%", 3},
        {"0px", 3},
        {"0%", 2},
        {"nowrap", 6},
        {"wrap", 4},
        {"hidden", 6},
        {"visible", 7},
        {"scroll", 6},
        {"absolute", 8},
        {"relative", 8},
        {"fixed", 5},
        {"sticky", 6},
        {"static", 6},
        {"flex", 4},
        {"grid", 4},
        {"block", 5},
        {"inline", 6},
        {"inline-block", 12},
        {"inline-flex", 11},
        {"inline-grid", 11},
        {"center", 6},
        {"start", 5},
        {"end", 3},
        {"space-between", 13},
        {"space-around", 12},
        {"space-evenly", 12},
        {"stretch", 7},
        {"baseline", 8},
        {"normal", 6},
        {"bold", 4},
        {"bolder", 6},
        {"lighter", 7},
        {"italic", 6},
        {"uppercase", 9},
        {"lowercase", 9},
        {"capitalize", 10},
        {"underline", 9},
        {"overline", 8},
        {"line-through", 12},
        {"solid", 5},
        {"dashed", 6},
        {"dotted", 6},
        {"double", 6},
        {"groove", 6},
        {"ridge", 5},
        {"inset", 5},
        {"outset", 6},
        {"pointer", 7},
        {"default", 7},
        {"text", 4},
        {"move", 4},
        {"not-allowed", 11},
        {"grab", 4},
        {"grabbing", 8},
        {"zoom-in", 7},
        {"zoom-out", 8},
        {"row", 3},
        {"column", 6},
        {"row-reverse", 11},
        {"column-reverse", 14},
        {"ease", 4},
        {"ease-in", 7},
        {"ease-out", 8},
        {"ease-in-out", 11},
        {"linear", 6},
        {"forwards", 8},
        {"backwards", 9},
        {"both", 4},
        {"infinite", 8},
        {"alternate", 9},
        {"reverse", 7},
        {"alternate-reverse", 17},
        {"running", 7},
        {"paused", 6},
        {"Helvetica", 9},
        {"Helvetica Neue", 14},
        {"Helvetica,", 10},
        {"Arial", 5},
        {"Arial,", 6},
        {"sans-serif", 10},
        {"serif", 5},
        {"monospace", 9},
        {"-apple-system", 13},
        {"BlinkMacSystemFont", 18},
        {"Segoe UI", 8},
        {"Roboto", 6},
        {"system-ui", 9},
        {"24px", 4},
        {"20px", 4},
        {"16px", 4},
        {"14px", 4},
        {"12px", 4},
        {"10px", 4},
        {"8px", 3},
        {"6px", 3},
        {"4px", 3},
        {"2px", 3},
        {"1px", 3},
        {"0.5px", 5},
        {"48px", 4},
        {"40px", 4},
        {"36px", 4},
        {"32px", 4},
        {"28px", 4},
        {"18px", 4},
        {"64px", 4},
        {"56px", 4},
        {"72px", 4},
        {"80px", 4},
        {"96px", 4},
        {"100px", 5},
        {"120px", 5},
        {"150px", 5},
        {"200px", 5},
        {"250px", 5},
        {"300px", 5},
        {"400px", 5},
        {"500px", 5},
        {"0.25rem", 7},
        {"0.5rem", 6},
        {"0.75rem", 7},
        {"1rem", 4},
        {"1.25rem", 7},
        {"1.5rem", 6},
        {"1.75rem", 7},
        {"2rem", 4},
        {"2.5rem", 6},
        {"3rem", 4},
        {"4rem", 4},
        {"5rem", 4},
        {"6rem", 4},
        {"8rem", 4},
        {"10rem", 5},
        {"12rem", 5},
        {"16rem", 5},
        {"0.5em", 5},
        {"1em", 3},
        {"1.5em", 5},
        {"2em", 3},
        {"100vh", 5},
        {"100vw", 5},
        {"50vh", 4},
        {"50vw", 4},
        {"color:#fff", 10},
        {"color:#000", 10},
        {"color:transparent", 17},
        {"color:inherit", 13},
        {"background-color:#fff", 21},
        {"background-color:#000", 21},
        {"background-color:transparent", 28},
        {"background:#fff", 15},
        {"background:#000", 15},
        {"background:transparent", 22},
        {"background:none", 15},
        {"border-color:#", 14},
        {"border-color:transparent", 24},
        {"#fff", 4},
        {"#000", 4},
        {"#ffffff", 7},
        {"#000000", 7},
        {"#333", 4},
        {"#666", 4},
        {"#999", 4},
        {"#ccc", 4},
        {"#eee", 4},
        {"#f5f5f5", 7},
        {"#e5e5e5", 7},
        {"#d4d4d4", 7},
        {"#a3a3a3", 7},
        {"#737373", 7},
        {"#525252", 7},
        {"#404040", 7},
        {"#262626", 7},
        {"#171717", 7},
        {"#fafafa", 7},
        {"transform:translate(", 20},
        {"transform:translateX(", 21},
        {"transform:translateY(", 21},
        {"transform:scale(", 16},
        {"transform:rotate(", 17},
        {"transform:none", 14},
        {"transform:", 10},
        {"transition:all", 14},
        {"transition:none", 15},
        {"transition:opacity", 18},
        {"transition:transform", 20},
        {"transition:color", 16},
        {"transition:background", 21},
        {"animation:none", 14},
        {"animation-fill-mode:", 20},
        {"animation-iteration-count:", 26},
        {"animation-delay:", 16},
        {"line-height:1", 13},
        {"line-height:1.5", 15},
        {"line-height:1.25", 16},
        {"line-height:1.75", 16},
        {"line-height:2", 13},
        {"line-height:normal", 18},
        {"border-radius:0", 15},
        {"border-radius:50%", 17},
        {"border-radius:4px", 17},
        {"border-radius:8px", 17},
        {"border-radius:9999px", 20},
        {"z-index:0", 9},
        {"z-index:1", 9},
        {"z-index:10", 10},
        {"z-index:50", 10},
        {"z-index:100", 11},
        {"z-index:999", 11},
        {"z-index:9999", 12},
        {"z-index:-1", 10},
        {":first-of-type", 14},
        {":last-of-type", 13},
        {":nth-of-type(", 13},
        {":only-child", 11},
        {":only-of-type", 13},
        {":empty", 6},
        {":checked", 8},
        {":disabled", 9},
        {":enabled", 8},
        {":required", 9},
        {":optional", 9},
        {":valid", 6},
        {":invalid", 8},
        {":focus-visible", 14},
        {":focus-within", 13},
        {"::placeholder", 13},
        {"::selection", 11},
        {"::first-line", 12},
        {"::first-letter", 14},
        {"640px)", 6},
        {"768px)", 6},
        {"1024px)", 7},
        {"1280px)", 7},
        {"1536px)", 7},
        {"-webkit-", 8},
        {"-webkit-transform", 17},
        {"-webkit-transition", 18},
        {"-webkit-animation", 17},
        {"-webkit-box", 11},
        {"-webkit-flex", 12},
        {"-webkit-appearance", 18},
        {"-webkit-font-smoothing", 22},
        {"-webkit-text-size-adjust", 24},
        {"-webkit-tap-highlight-color", 27},
        {"-webkit-overflow-scrolling", 26},
        {"-webkit-backface-visibility", 27},
        {"-moz-", 5},
        {"-moz-appearance", 15},
        {"-moz-osx-font-smoothing", 23},
        {"-ms-", 4},
        {"-ms-flex", 8},
        {"-ms-flexbox", 11},
        {"-ms-overflow-style", 18},
        {":0;", 3},
        {":1;", 3},
        {":auto;", 6},
        {":none;", 6},
        {":inherit;", 9},
        {":initial;", 9},
        {":unset;", 7},
        {":transparent;", 13},
        {":hidden;", 8},
        {":visible;", 9},
        {":flex;", 6},
        {":block;", 7},
        {":grid;", 6},
        {":center;", 8},
        {":pointer;", 9},
        {":nowrap;", 8},
        {":normal;", 8},
        {":bold;", 6},
        {":100%;", 6},
        {":50%;", 5},
        {";}", 2},
        {";}\n", 3},
        {"}\n\n", 3},
        {"}\n", 2},
        {"{\n", 2},
        {": ", 2},
        {", ", 2},
        {";\n", 2},
    };
    return dict;
}

// =============================================================================
// TIER 3: PATTERNS 483+ (2-byte codes)
// =============================================================================

inline const std::vector<PatternEntry>& getTier3Dict() {
    static const std::vector<PatternEntry> dict = {
        {"position:absolute;top:0;left:0", 30},
        {"position:absolute;top:0;right:0", 31},
        {"position:absolute;bottom:0;left:0", 33},
        {"position:absolute;bottom:0;right:0", 34},
        {"position:fixed;top:0;left:0", 27},
        {"display:flex;align-items:center", 31},
        {"display:flex;justify-content:center", 35},
        {"display:flex;flex-direction:column", 34},
        {"display:flex;flex-wrap:wrap", 27},
        {"display:grid;place-items:center", 31},
        {"width:100%;height:100%", 22},
        {"top:0;left:0;right:0;bottom:0", 29},
        {"margin:0 auto", 13},
        {"padding:0 0", 11},
        {"background-position:center", 26},
        {"background-position:center center", 33},
        {"background-size:cover;background-position:center", 48},
        {"background-repeat:no-repeat;background-size:cover", 49},
        {"transform:translateX(-50%)", 26},
        {"transform:translateY(-50%)", 26},
        {"transform:translate(-50%,-50%)", 30},
        {"transform:scale(1)", 18},
        {"transform:scale(0)", 18},
        {"transform:rotate(0deg)", 22},
        {"transform:rotate(90deg)", 23},
        {"transform:rotate(180deg)", 24},
        {"transform:rotate(45deg)", 23},
        {"transition:all 0.2s", 19},
        {"transition:all 0.3s", 19},
        {"transition:all 0.15s", 20},
        {"transition:opacity 0.2s", 23},
        {"transition:transform 0.2s", 25},
        {"transition:all ease-in-out", 26},
        {"transition:all cubic-bezier(", 28},
        {"box-sizing:border-box;", 22},
        {"font-smoothing:antialiased", 26},
        {"-webkit-font-smoothing:antialiased", 34},
        {"-moz-osx-font-smoothing:grayscale", 33},
        {"text-rendering:optimizeLegibility", 33},
        {"pointer-events:none", 19},
        {"user-select:none", 16},
        {"-webkit-user-select:none", 24},
        {"touch-action:manipulation", 25},
        {"will-change:transform", 21},
        {"will-change:opacity", 19},
        {"backface-visibility:hidden", 26},
        {"-webkit-backface-visibility:hidden", 34},
        {"appearance:none", 15},
        {"-webkit-appearance:none", 23},
        {"var(--spacing-", 14},
        {"var(--color-", 12},
        {"var(--font-", 11},
        {"var(--border-", 13},
        {"var(--shadow-", 13},
        {"var(--radius-", 13},
        {"var(--tw-", 9},
        {"var(--bs-", 9},
        {"var(--fds-", 10},
        {"var(--ig-", 9},
        {".flex{display:flex}", 19},
        {".grid{display:grid}", 19},
        {".block{display:block}", 21},
        {".hidden{display:none}", 21},
        {".relative{position:relative}", 28},
        {".absolute{position:absolute}", 28},
        {".fixed{position:fixed}", 22},
        {".sticky{position:sticky}", 24},
        {" > *:not(:last-child)", 21},
        {" > *:not(:first-child)", 22},
        {" > *:first-child", 16},
        {" > *:last-child", 15},
        {" + ", 3},
        {" ~ ", 3},
        {", .", 3},
        {",\n.", 3},
        {" {\n  ", 5},
        {" {\n    ", 7},
        {"0%{", 3},
        {"100%{", 5},
        {"50%{", 4},
        {"from{", 5},
        {"to{", 3},
        {"rgba(0,0,0,", 11},
        {"rgba(255,255,255,", 17},
        {"rgba(0,0,0,0)", 13},
        {"rgba(0,0,0,0.1)", 15},
        {"rgba(0,0,0,0.2)", 15},
        {"rgba(0,0,0,0.3)", 15},
        {"rgba(0,0,0,0.5)", 15},
        {"rgba(0,0,0,0.8)", 15},
        {"rgba(255,255,255,0)", 19},
        {"rgba(255,255,255,0.1)", 21},
        {"rgba(255,255,255,0.5)", 21},
        {"rgba(255,255,255,0.8)", 21},
        {"cubic-bezier(0.4,0,0.2,1)", 25},
        {"cubic-bezier(0,0,0.2,1)", 23},
        {"cubic-bezier(0.4,0,1,1)", 23},
        {"cubic-bezier(0.25,0.1,0.25,1)", 29},
        {"box-shadow:0 0", 14},
        {"box-shadow:none", 15},
        {"box-shadow:0 1px", 16},
        {"box-shadow:0 2px", 16},
        {"box-shadow:0 4px", 16},
        {"box-shadow:inset", 16},
    };
    return dict;
}

// =============================================================================
// HELPER FUNCTIONS
// =============================================================================

/**
 * Get combined size of all tiers
 */
inline size_t getTotalPatternCount() {
    return getTier1Dict().size() + getTier2Dict().size() + getTier3Dict().size();
}

/**
 * Get pattern by global index (across all tiers)
 */
inline const char* getPatternByIndex(int index, size_t& outLength) {
    const auto& tier1 = getTier1Dict();
    const auto& tier2 = getTier2Dict();
    const auto& tier3 = getTier3Dict();

    if (index < 0) {
        outLength = 0;
        return nullptr;
    }

    size_t idx = static_cast<size_t>(index);

    if (idx < tier1.size()) {
        outLength = tier1[idx].length;
        return tier1[idx].pattern;
    }

    idx -= tier1.size();
    if (idx < tier2.size()) {
        outLength = tier2[idx].length;
        return tier2[idx].pattern;
    }

    idx -= tier2.size();
    if (idx < tier3.size()) {
        outLength = tier3[idx].length;
        return tier3[idx].pattern;
    }

    outLength = 0;
    return nullptr;
}

/**
 * Match result
 */
struct PatternMatch {
    int index;
    int length;
    int savings;  // length - encoded_size
};

/**
 * Find best pattern match at position
 */
inline PatternMatch findBestMatch(const uint8_t* data, size_t dataLen, size_t pos) {
    PatternMatch best = {-1, 0, 0};

    const auto& tier1 = getTier1Dict();
    const auto& tier2 = getTier2Dict();
    const auto& tier3 = getTier3Dict();

    // Check Tier 1 (1-byte encoding, so savings = length - 1)
    for (size_t i = 0; i < tier1.size(); ++i) {
        const auto& entry = tier1[i];
        if (pos + entry.length <= dataLen) {
            if (memcmp(data + pos, entry.pattern, entry.length) == 0) {
                int savings = static_cast<int>(entry.length) - 1;
                if (savings > best.savings) {
                    best.index = static_cast<int>(i);
                    best.length = static_cast<int>(entry.length);
                    best.savings = savings;
                }
            }
        }
    }

    // Check Tier 2 (2-byte encoding, so savings = length - 2)
    for (size_t i = 0; i < tier2.size(); ++i) {
        const auto& entry = tier2[i];
        if (pos + entry.length <= dataLen) {
            if (memcmp(data + pos, entry.pattern, entry.length) == 0) {
                int savings = static_cast<int>(entry.length) - 2;
                if (savings > best.savings) {
                    best.index = static_cast<int>(tier1.size() + i);
                    best.length = static_cast<int>(entry.length);
                    best.savings = savings;
                }
            }
        }
    }

    // Check Tier 3 (2-byte encoding, so savings = length - 2)
    for (size_t i = 0; i < tier3.size(); ++i) {
        const auto& entry = tier3[i];
        if (pos + entry.length <= dataLen) {
            if (memcmp(data + pos, entry.pattern, entry.length) == 0) {
                int savings = static_cast<int>(entry.length) - 2;
                if (savings > best.savings) {
                    best.index = static_cast<int>(tier1.size() + tier2.size() + i);
                    best.length = static_cast<int>(entry.length);
                    best.savings = savings;
                }
            }
        }
    }

    return best;
}

/**
 * Encode pattern reference
 */
inline void encodePatternRef(std::vector<uint8_t>& output, int index) {
    if (index < 128) {
        // Tier 1: 1 byte
        output.push_back(static_cast<uint8_t>(index));
    } else {
        // Tier 2/3: 2 bytes (0x80|high, low)
        output.push_back(0x80 | ((index >> 8) & 0x0F));
        output.push_back(index & 0xFF);
    }
}

/**
 * Build pattern lookup map for fast encoding
 */
inline std::unordered_map<std::string, int>& getPatternMap() {
    static std::unordered_map<std::string, int> map;
    static bool initialized = false;

    if (!initialized) {
        const auto& tier1 = getTier1Dict();
        const auto& tier2 = getTier2Dict();
        const auto& tier3 = getTier3Dict();

        for (size_t i = 0; i < tier1.size(); ++i) {
            map[tier1[i].pattern] = static_cast<int>(i);
        }

        for (size_t i = 0; i < tier2.size(); ++i) {
            map[tier2[i].pattern] = static_cast<int>(tier1.size() + i);
        }

        for (size_t i = 0; i < tier3.size(); ++i) {
            map[tier3[i].pattern] = static_cast<int>(tier1.size() + tier2.size() + i);
        }

        initialized = true;
    }

    return map;
}

} // namespace css
} // namespace boom

#endif // BOOM_CSS_DICT_HPP
