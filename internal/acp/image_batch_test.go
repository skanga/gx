package acp

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"
)

func TestEmbeddedImageBatch(t *testing.T) {
	data := []byte("GIF89a\n\x00")
	input := append([]byte{0, 1, 0, 0, 0, byte(len(data))}, data...)
	reader := bufio.NewReader(bytes.NewReader(append(input, []byte("{}\n")...)))
	images, err := readImageBatch(reader, false)
	if err != nil || len(images) != 1 || !bytes.Equal(images[0], data) {
		t.Fatalf("read image batch: %v, %v", images, err)
	}
	block := promptBlock{MimeType: json.RawMessage(`"image/gif"`), Attachment: json.RawMessage("0")}
	image, issue := block.image(true, images)
	if issue != nil || image.MediaType != "image/gif" {
		t.Fatalf("resolve reference: %v", issue)
	}
	if _, issue := block.image(true, images); issue == nil {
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
		if _, err := readImageBatch(bufio.NewReader(bytes.NewReader(prefix)), false); err == nil {
			t.Fatalf("accepted malformed image batch %x", prefix)
		}
	}
}

func TestEmbeddedAttachmentIDs(t *testing.T) {
	var frame bytes.Buffer
	frame.Write([]byte{0, 2})
	for _, id := range []uint32{0x7fffffff, 1} {
		binary.Write(&frame, binary.BigEndian, id)
		frame.Write([]byte{0, 0, 0, 7})
		frame.WriteString("GIF89a")
		frame.WriteByte(byte(id))
	}
	images, err := readImageBatch(bufio.NewReader(&frame), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint32{0, 2, 1, 1, 0x7fffffff} {
		ref, _ := json.Marshal(id)
		block := promptBlock{MimeType: json.RawMessage(`"image/gif"`), Attachment: ref}
		expected := images[id]
		img, issue := block.image(true, images)
		if expected == nil {
			if issue == nil {
				t.Fatalf("accepted absent attachment %d", id)
			}
		} else if issue != nil || img.Base64 != base64.StdEncoding.EncodeToString(expected) {
			t.Fatalf("attachment %d: %+v %v", id, img, issue)
		}
	}
	if len(images) != 0 {
		t.Fatal("unused attachments")
	}
}

func TestInvalidEmbeddedAttachmentIDs(t *testing.T) {
	for _, id := range []uint32{0, 42, 0x80000000} {
		var frame bytes.Buffer
		frame.Write([]byte{0, 2})
		for _, n := range []uint32{42, id} {
			binary.Write(&frame, binary.BigEndian, n)
			frame.Write([]byte{0, 0, 0, 1, 1})
		}
		if _, err := readImageBatch(bufio.NewReader(&frame), true); err == nil {
			t.Fatalf("accepted id %d", id)
		}
	}
}
