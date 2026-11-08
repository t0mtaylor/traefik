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
