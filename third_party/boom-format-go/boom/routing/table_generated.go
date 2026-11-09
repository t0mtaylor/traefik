// GENERATED FILE - DO NOT EDIT.
// Source: src/routing/routing-table.json
// Regenerate: node scripts/generate-routing-table.mjs
// Verify:     node scripts/generate-routing-table.mjs --check

package boomrouting

// TableSchema is the schema version this file was generated from.
const TableSchema = 1

var engineSpecs = map[Engine]EngineSpec{
	Micro: {Kind: KindOctets, Wire: "self-framed 0xB1 coded / 0xB9 stored", Shapes: []Shape{ShapeJson},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}},
	Binary_object: {Kind: KindDocument, Wire: "BOOM v1 flag 0x00, or 0x01 with the shared dictionary", Shapes: []Shape{ShapeJson},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}},
	Json_lz_turbo: {Kind: KindDocument, Wire: "BOOM v2 flag 0x16", Shapes: []Shape{ShapeJson},
		Profiles: []Profile{ProfileBatch}},
	Columnar_entropy: {Kind: KindDocument, Wire: "self-framed 0xC1 coded / 0xC9 stored", Shapes: []Shape{ShapeJson},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}},
	Quantum_json: {Kind: KindOctets, Wire: "BOOM v2 flag 0x25, Quantum JSON (RAW+ZSTD strategy 0x51 via libboom_lz)", Shapes: []Shape{ShapeJson},
		Profiles: []Profile{ProfileBatch}},
	Text_lz: {Kind: KindOctets, Wire: "BOOM v2 flag 0x01, store guard emits 0x06", Shapes: []Shape{ShapeJson, ShapeText},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}},
	Streaming_lz: {Kind: KindOctets, Wire: "BOOM v2 flag 0x81", Shapes: []Shape{ShapeJson, ShapeText},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}},
	Quantum_boom: {Kind: KindOctets, Wire: "BOOM v2 flag 0x26", Shapes: []Shape{ShapeBoom_binary},
		Profiles: []Profile{ProfileInteractive, ProfileBatch}},
}

var bands = []Band{
	{
		ID:      "sub-rans",
		MinSize: 0,
		MaxSize: 2048,
		Rows: map[Shape]Row{
			ShapeJson: {ID: "sub-rans-json", MinSize: 16, Quality: -1,
				Candidates:    []Engine{Micro, Binary_object},
				MaxCandidates: map[Profile]int{ProfileInteractive: 2, ProfileBatch: 2}},
			ShapeBoom_binary: {ID: "sub-rans-boom", MinSize: 50, Quality: -1,
				Candidates:    []Engine{Quantum_boom},
				MaxCandidates: map[Profile]int{ProfileInteractive: 1, ProfileBatch: 1}},
		},
	},
	{
		ID:      "buffered",
		MinSize: 2048,
		MaxSize: 10240,
		Rows: map[Shape]Row{
			ShapeJson: {ID: "buffered-json", MinSize: 2048, Quality: 6,
				Candidates:    []Engine{Micro, Binary_object, Text_lz},
				MaxCandidates: map[Profile]int{ProfileInteractive: 3, ProfileBatch: 3}},
			ShapeText: {ID: "buffered-text", MinSize: 2048, Quality: 6,
				Candidates:    []Engine{Text_lz},
				MaxCandidates: map[Profile]int{ProfileInteractive: 1, ProfileBatch: 1}},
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
				Candidates:    []Engine{Streaming_lz, Columnar_entropy, Micro, Text_lz, Quantum_json, Json_lz_turbo},
				MaxCandidates: map[Profile]int{ProfileInteractive: 4, ProfileBatch: 6}},
			ShapeText: {ID: "streamed-text", MinSize: 10240, Quality: 6,
				Candidates:    []Engine{Streaming_lz, Text_lz},
				MaxCandidates: map[Profile]int{ProfileInteractive: 1, ProfileBatch: 2}},
			ShapeBoom_binary: {ID: "streamed-boom", MinSize: 10240, Quality: -1,
				Candidates:    []Engine{Quantum_boom},
				MaxCandidates: map[Profile]int{ProfileInteractive: 1, ProfileBatch: 1}},
		},
	},
}
