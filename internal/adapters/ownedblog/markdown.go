package ownedblog

import "github.com/dhawalhost/hci/internal/content"

// Markdown rebuilds editable Markdown for a document that has no Markdown original.
func Markdown(doc content.CanonicalDocument) string {
	doc.Metadata.Title = "" // keep a leading heading: the editor must not lose text
	return toMarkdown(doc)
}
