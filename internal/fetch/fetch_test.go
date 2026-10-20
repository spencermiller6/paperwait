package fetch

import (
	"strings"
	"testing"
	"time"

	"github.com/mmcdole/gofeed"
)

// A trimmed-down YouTube channel feed: the description is only in media:group.
const youtubeFeed = `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns:yt="http://www.youtube.com/xml/schemas/2015" xmlns:media="http://search.yahoo.com/mrss/" xmlns="http://www.w3.org/2005/Atom">
 <title>Channel</title>
 <entry>
  <id>yt:video:abc</id>
  <title>A video</title>
  <link rel="alternate" href="https://www.youtube.com/watch?v=abc"/>
  <author><name>Channel</name></author>
  <published>2026-10-19T12:00:00+00:00</published>
  <media:group>
   <media:title>A video</media:title>
   <media:description>Today's video is sponsored by &lt;b&gt;Someone&lt;/b&gt;.</media:description>
  </media:group>
 </entry>
 <entry>
  <id>yt:video:def</id>
  <title>A short</title>
  <link rel="alternate" href="https://www.youtube.com/shorts/def"/>
  <published>2026-10-19T11:00:00+00:00</published>
  <summary>Its own summary wins.</summary>
  <media:group><media:description>Not this.</media:description></media:group>
 </entry>
</feed>`

func TestYouTubeDescriptions(t *testing.T) {
	feed, err := gofeed.NewParser().ParseString(youtubeFeed)
	if err != nil {
		t.Fatal(err)
	}
	video := toNewItem(feed.Items[0], time.Now())
	if video.Summary != "Today's video is sponsored by Someone." || video.Author != "Channel" ||
		video.Link != "https://www.youtube.com/watch?v=abc" {
		t.Errorf("video: %+v", video)
	}
	if short := toNewItem(feed.Items[1], time.Now()); !strings.HasPrefix(short.Summary, "Its own summary wins") {
		t.Errorf("short: %+v", short)
	}
}
