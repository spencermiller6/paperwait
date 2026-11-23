package reader

import (
	"bytes"
	"fmt"
	htmltemplate "html/template"
)

// A FolderMenu is a saved story's menu of folders to file it in, posting to
// Action, with the folder it's in marked.
type FolderMenu struct {
	Action  string
	Current string   // the folder it's in
	Folders []string // every folder, in order
	Unsave  bool     // whether it offers to unsave the story too
}

// HTML renders the menu.
func (m FolderMenu) HTML() (htmltemplate.HTML, error) {
	var buf bytes.Buffer
	if err := htmlTmpl.ExecuteTemplate(&buf, "folders", m); err != nil {
		return "", fmt.Errorf("render folder menu: %w", err)
	}
	return htmltemplate.HTML(buf.String()), nil
}
