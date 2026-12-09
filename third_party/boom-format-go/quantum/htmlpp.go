package quantum

var htmlppPatterns = [7]string{
	`<h3><a href="https://oceanofpdf.com/category/authors/`,
	`https://oceanofpdf.com/category/authors/`,
	`https://oceanofpdf.com/`,
	`</a>  (`,
	`)</h3>`,
	`<h3><a href="`,
	`">`,
}

// htmlPatternRestoreBounded is HTMLPatternRestore with the decompression-amplification bound.
// A control byte 0x01-0x07 expands to as much as 53 bytes (pattern[0]), so a frame of all
// 0x01 inflates ~53x; the exact output size is computed first, refused if it exceeds budget,
// and only then is the output built.
func htmlPatternRestoreBounded(data []byte, budget uint64) ([]byte, error) {
	var produced uint64
	for _, b := range data {
		if b >= 0x01 && b <= 0x07 {
			produced += uint64(len(htmlppPatterns[b-1]))
		} else {
			produced++
		}
	}
	if produced > budget {
		return nil, transformAmplificationErr("HTML pattern restore", produced, budget)
	}
	return HTMLPatternRestore(data), nil
}

// HTMLPatternRestore expands control bytes 0x01-0x07 back to their
// corresponding HTML/URL pattern strings.  This reverses the html_pattern_dedup
// preprocessing applied by ENGINE #19.
func HTMLPatternRestore(data []byte) []byte {
	var output []byte
	for _, b := range data {
		if b >= 0x01 && b <= 0x07 {
			output = append(output, []byte(htmlppPatterns[b-1])...)
		} else {
			output = append(output, b)
		}
	}
	return output
}
