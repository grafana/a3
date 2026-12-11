package providers

// Image is one image sent inline with a prompt.
type Image struct {
	// MediaType is the image/* type, such as image/png.
	MediaType string
	// Data is the file content in standard base64.
	Data string
}

// Attachment is one non-image file offered to an ACP agent with a prompt.
type Attachment struct {
	Path      string
	Name      string
	MediaType string
	PathOnly  bool
}
