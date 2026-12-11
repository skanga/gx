package acp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"testing"
)

func TestEmbeddedImageBatch(t *testing.T) {
	data := []byte("GIF89a\n\x00")
	input := append([]byte{0, 1, 0, 0, 0, byte(len(data))}, data...)
	reader := bufio.NewReader(bytes.NewReader(append(input, []byte("{}\n")...)))
	images, err := readImageBatch(reader)
	if err != nil || len(images) != 1 || !bytes.Equal(images[0], data) {
		t.Fatalf("read image batch: %v, %v", images, err)
	}
	block := promptBlock{MimeType: json.RawMessage(`"image/gif"`), Attachment: json.RawMessage("0")}
	image, issue := block.image(true, images...)
	if issue != nil || image.MediaType != "image/gif" {
		t.Fatalf("resolve reference: %v", issue)
	}
	if _, issue := block.image(true, images...); issue == nil {
		t.Fatal("consumed image reference resolved twice")
	}
	line, overflow, err := readFrame(reader)
	if err != nil || overflow || string(line) != "{}" {
		t.Fatalf("frame following image batch: %q, %v", line, err)
	}
}

func TestMalformedEmbeddedImageBatch(t *testing.T) {
	for _, prefix := range [][]byte{
		{0}, {0, 0}, {0, 9}, {0, 1, 0, 0}, {0, 1, 0, 0, 0, 0},
		{0, 1, 255, 255, 255, 255}, {0, 1, 0, 0, 0, 2, 42},
	} {
		if _, err := readImageBatch(bufio.NewReader(bytes.NewReader(prefix))); err == nil {
			t.Fatalf("accepted malformed image batch %x", prefix)
		}
	}
}
