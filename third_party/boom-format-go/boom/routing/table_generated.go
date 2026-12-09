// GENERATED FILE - DO NOT EDIT.
// Source: src/routing/routing-table.json
// Regenerate: node scripts/generate-routing-table.mjs
// Verify:     node scripts/generate-routing-table.mjs --check

package boomrouting

// TableSchema is the schema version this file was generated from.
const TableSchema = 1

// Request-path prune modes: libboom_lz PRUNE_* (= routing_c.h BOOM_PPT_PRUNE_*).
const (
	PruneCascade      PruneMode = 1 // "cascade"
	PruneNoLRD        PruneMode = 2 // "no-lrd"
	PruneCascadeNoLRD PruneMode = 3 // "cascade-no-lrd"
	PruneTF0          PruneMode = 4 // "tf0"
)

var pruneModeNames = map[PruneMode]string{
	1: "cascade",
	2: "no-lrd",
	3: "cascade-no-lrd",
	4: "tf0",
}

// serverPolicy: the 0x28 server defaults and the bounds a server-level directive may move
// each within (routing-table.json serverPolicy; routing_c.h BOOM_SERVER_POLICY_*). Read it
// through Policy(); Validate() refuses a malformed one.
var serverPolicy = ServerPolicy{
	InlineMaxBytes:      PolicyValue{Default: 65536, Min: 1, Max: 65536, Unit: "bytes"},
	SyncMaxBytes:        PolicyValue{Default: 8388608, Min: 1, Max: 2147483647, Unit: "bytes"},
	CollectMaxBytes:     PolicyValue{Default: 16777216, Min: 1, Max: 2147483647, Unit: "bytes"},
	EncodeSlots:         PolicyValue{Default: 2, Min: 1, Max: 64, Unit: "count"},
	BusyWaitMs:          PolicyValue{Default: 1000, Min: 0, Max: 60000, Unit: "ms"},
	CacheSizeBytes:      PolicyValue{Default: 67108864, Min: 0, Max: 2147483647, Unit: "bytes"},
	ReleaseSizeBytes:    PolicyValue{Default: 65536, Min: 0, Max: 2147483647, Unit: "bytes"},
	AsyncMaxInflight:    PolicyValue{Default: 2, Min: 2, Max: 2, Unit: "count"},
	PpmdMaxBytes:        PolicyValue{Default: 262144, Min: 0, Max: 2147483647, Unit: "bytes"},
	PrimedModelCacheMiB: PolicyValue{Default: 512, Min: 16, Max: 4096, Unit: "MiB"},
}

var engineSpecs = map[Engine]EngineSpec{
	Micro: {Kind: KindOctets, Wire: "self-framed 0xB1 coded / 0xB9 stored", Shapes: []Shape{ShapeJson},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}, Streamable: false},
	Binary_object: {Kind: KindDocument, Wire: "BOOM v1 flag 0x00, or 0x01 with the shared dictionary", Shapes: []Shape{ShapeJson},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}, Streamable: false},
	Json_lz_turbo: {Kind: KindDocument, Wire: "BOOM v2 flag 0x16", Shapes: []Shape{ShapeJson},
		Profiles: []Profile{ProfileBatch}, Streamable: false},
	Columnar_entropy: {Kind: KindDocument, Wire: "self-framed 0xC1 coded / 0xC9 stored", Shapes: []Shape{ShapeJson},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}, Streamable: false},
	Quantum_json: {Kind: KindOctets, Wire: "BOOM v2 flag 0x25, Quantum JSON (RAW+ZSTD strategy 0x51 via libboom_lz)", Shapes: []Shape{ShapeJson, ShapeJson_octets},
		Profiles: []Profile{ProfileBatch}, Streamable: false},
	Json_struct_ppmd: {Kind: KindOctets, Wire: "BOOM v2 flag 0x29, structural PPMd JSON (DEDUP / SPLIT / TOKPACK / TOKREF)", Shapes: []Shape{ShapeJson},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}, Streamable: false},
	Text_lz: {Kind: KindOctets, Wire: "BOOM v2 flag 0x01, store guard emits 0x06", Shapes: []Shape{ShapeJson, ShapeText, ShapeJson_octets},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}, Streamable: false},
	Ppt28_interactive: {Kind: KindOctets, Wire: "BOOM v2 flag 0x28, primed PPMd text, encoder mode interactive", Shapes: []Shape{ShapeJson, ShapeText, ShapeJson_octets},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}, Streamable: false,
		RequestPath: &RequestPath{PruneMinBytes: 10240, Prune: PruneCascade}},
	Ppt28_batch: {Kind: KindOctets, Wire: "BOOM v2 flag 0x28, primed PPMd text, encoder mode batch (CM at any size)", Shapes: []Shape{ShapeJson, ShapeText, ShapeJson_octets},
		Profiles: []Profile{ProfileBatch}, Streamable: false,
		CacheFill: &CacheFill{DecodeBytesPerSec: 3000000, DecodeFloorMs: 5, Margin: 0.9, DecodeReps: 3}},
	Streaming_lz: {Kind: KindOctets, Wire: "BOOM v2 flag 0x81", Shapes: []Shape{ShapeJson, ShapeText, ShapeJson_octets},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}, Streamable: true},
	Ppmd_text: {Kind: KindOctets, Wire: "BOOM v2 flag 0x1B (two methods: var.H 0x02 length-prefixed, var.I 0x01 EndMarker)", Shapes: []Shape{ShapeText},
		Profiles: []Profile{ProfileBatch}, Streamable: false},
	Quantum_boom: {Kind: KindOctets, Wire: "BOOM v2 flag 0x26", Shapes: []Shape{ShapeBoom_binary},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}, Streamable: false},
	Json_ppmd_dict: {Kind: KindOctets, Wire: "BOOM v2 flag 0x27, dict-primed PPMd over the exact bytes", Shapes: []Shape{ShapeJson_octets},
		Profiles: []Profile{ProfileBatch}, Streamable: false},
}

var bands = []Band{
	{
		ID:      "sub-rans",
		MinSize: 0,
		MaxSize: 2048,
		Rows: map[Shape]Row{
			ShapeJson: {ID: "sub-rans-json", MinSize: 16, Quality: -1,
				Candidates:    []Engine{Micro, Binary_object, Ppt28_interactive, Columnar_entropy},
				MaxCandidates: map[Profile]int{ProfileInteractive: 3, ProfileBatch: 4}},
			ShapeText: {ID: "sub-rans-text", MinSize: 256, Quality: -1,
				Candidates:    []Engine{Ppt28_interactive},
				MaxCandidates: map[Profile]int{ProfileInteractive: 1, ProfileBatch: 1}},
			ShapeBoom_binary: {ID: "sub-rans-boom", MinSize: 50, Quality: -1,
				Candidates:    []Engine{Quantum_boom},
				MaxCandidates: map[Profile]int{ProfileInteractive: 1, ProfileBatch: 1}},
			ShapeJson_octets: {ID: "sub-rans-json-octets", MinSize: 16, Quality: 6,
				Candidates:    []Engine{Json_ppmd_dict, Text_lz, Ppt28_interactive, Quantum_json},
				MaxCandidates: map[Profile]int{ProfileInteractive: 2, ProfileBatch: 4}},
		},
	},
	{
		ID:      "buffered",
		MinSize: 2048,
		MaxSize: 10240,
		Rows: map[Shape]Row{
			ShapeJson: {ID: "buffered-json", MinSize: 2048, Quality: 6,
				Candidates:    []Engine{Micro, Binary_object, Text_lz, Ppt28_interactive, Ppt28_batch, Columnar_entropy},
				MaxCandidates: map[Profile]int{ProfileInteractive: 4, ProfileBatch: 6}},
			ShapeText: {ID: "buffered-text", MinSize: 2048, Quality: 6,
				Candidates:    []Engine{Ppt28_interactive, Text_lz, Ppt28_batch, Ppmd_text},
				MaxCandidates: map[Profile]int{ProfileInteractive: 2, ProfileBatch: 4}},
			ShapeBoom_binary: {ID: "buffered-boom", MinSize: 2048, Quality: -1,
				Candidates:    []Engine{Quantum_boom},
				MaxCandidates: map[Profile]int{ProfileInteractive: 1, ProfileBatch: 1}},
		},
	},
	{
		ID:      "streamed",
		MinSize: 10240,
		MaxSize: -1,
		Rows: map[Shape]Row{
			ShapeJson: {ID: "streamed-json", MinSize: 10240, Quality: 6,
				Candidates:    []Engine{Streaming_lz, Columnar_entropy, Micro, Text_lz, Json_struct_ppmd, Ppt28_interactive, Quantum_json, Json_lz_turbo, Ppt28_batch},
				MaxCandidates: map[Profile]int{ProfileInteractive: 6, ProfileBatch: 9}},
			ShapeText: {ID: "streamed-text", MinSize: 10240, Quality: 6,
				Candidates:        []Engine{Streaming_lz, Ppt28_batch, Ppmd_text, Text_lz, Ppt28_interactive},
				MaxCandidates:     map[Profile]int{ProfileInteractive: 2, ProfileBatch: 4},
				CandidateProfiles: map[Engine][]Profile{Text_lz: {ProfileBatch}}},
			ShapeBoom_binary: {ID: "streamed-boom", MinSize: 10240, Quality: -1,
				Candidates:    []Engine{Quantum_boom},
				MaxCandidates: map[Profile]int{ProfileInteractive: 1, ProfileBatch: 1}},
			ShapeJson_octets: {ID: "streamed-json-octets", MinSize: 10240, Quality: 6,
				Candidates:    []Engine{Streaming_lz, Ppt28_interactive, Json_ppmd_dict, Quantum_json, Ppt28_batch},
				MaxCandidates: map[Profile]int{ProfileInteractive: 2, ProfileBatch: 5}},
		},
	},
}
