package discover

import "testing"

func TestDescribe(t *testing.T) {
	for _, c := range []struct {
		page string
		want Page
	}{
		{`<html><head><title> Its
			title </title><meta name="description" content="About it."></head></html>`,
			Page{Title: "Its title", Description: "About it."}},
		{`<head><title>Plain</title><meta property="og:title" content="Open Graph">
			<meta property="og:site_name" content="Site"><meta property="og:description" content="OG about">
			<meta name="description" content="Plain about"></head>`,
			Page{Title: "Open Graph", Site: "Site", Description: "OG about"}},
		{`not a page at all`, Page{}},
	} {
		if got := describe([]byte(c.page)); got != c.want {
			t.Errorf("describe(%q) = %+v, want %+v", c.page, got, c.want)
		}
	}
}
