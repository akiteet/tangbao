package agent

import (
	"strings"
	"testing"
)

func TestAttachmentIsImageAndModelTextForTextOnlyVisionFallback(t *testing.T) {
	imgByMIME := Attachment{Path: "/tmp/upload-no-ext", SHA256: "abc", MediaType: "image/png"}
	imgByExt := Attachment{Path: "/tmp/screenshot.WEBP", SHA256: "def"}
	doc := Attachment{Path: "/tmp/notes.txt", SHA256: "ghi", MediaType: "text/plain"}

	if !imgByMIME.IsImage() {
		t.Fatal("expected image/png MediaType to be detected as image")
	}
	if !imgByExt.IsImage() {
		t.Fatal("expected .WEBP extension fallback to be detected as image")
	}
	if doc.IsImage() {
		t.Fatal("expected text/plain attachment not to be detected as image")
	}

	// Restored or text-only message without raw Images surfaces inspect_image hint.
	textOnlyMsg := Message{
		Role:        "user",
		Content:     "看看这个报错",
		Attachments: []Attachment{imgByMIME},
	}
	got := textOnlyMsg.ModelText()
	if !strings.Contains(got, "/tmp/upload-no-ext") || !strings.Contains(got, "inspect_image") {
		t.Fatalf("expected inspect_image guidance for text-only image attachment, got %q", got)
	}

	// Mixed text inline AttachmentText + image attachment after DropImages still surfaces image path.
	mixed := Message{
		Role:           "user",
		Content:        "分析一下",
		Attachments:    []Attachment{doc, imgByMIME},
		AttachmentText: "附件 \"/tmp/notes.txt\"\n```\nhello\n```",
		Images:         []string{"data:image/png;base64,AAAA"},
	}
	mixed.DropImages()
	if len(mixed.Images) != 0 {
		t.Fatalf("DropImages did not clear Images: %+v", mixed.Images)
	}
	gotMixed := mixed.ModelText()
	if !strings.Contains(gotMixed, "hello") || !strings.Contains(gotMixed, "/tmp/upload-no-ext") || !strings.Contains(gotMixed, "inspect_image") {
		t.Fatalf("mixed message after DropImages lost text or image hint: %q", gotMixed)
	}

	// Image-only message with Attachments after DropImages does not prepend redundant ImagePlaceholder.
	imgOnly := Message{
		Role:        "user",
		Attachments: []Attachment{imgByExt},
		Images:      []string{"data:image/webp;base64,BBBB"},
	}
	imgOnly.DropImages()
	if imgOnly.Content == ImagePlaceholder {
		t.Fatalf("unexpected ImagePlaceholder when attachment metadata is present: %q", imgOnly.Content)
	}
	if !strings.Contains(imgOnly.ModelText(), "/tmp/screenshot.WEBP") || !strings.Contains(imgOnly.ModelText(), "inspect_image") {
		t.Fatalf("unexpected image-only ModelText after DropImages: %q", imgOnly.ModelText())
	}

	// Native vision message with inline Images does not emit read-tool hint for the image.
	nativeVision := Message{
		Role:        "user",
		Content:     "描述图片",
		Attachments: []Attachment{imgByMIME},
		Images:      []string{"data:image/png;base64,AAAA"},
	}
	if strings.Contains(nativeVision.ModelText(), "read 工具") {
		t.Fatalf("native vision message should not suggest read tool for image: %q", nativeVision.ModelText())
	}
}

func TestModelTextWithVisionAndHistoryAwareness(t *testing.T) {
	oldImg := Attachment{Path: "/tmp/old-session-image.png", SHA256: "old", MediaType: "image/png"}
	newImg := Attachment{Path: "/tmp/new-image.png", SHA256: "new", MediaType: "image/png"}

	// 1. Native-vision model with reloaded historical image (Images stripped by sessionlog):
	// MUST NEVER inject text-only inspect_image guidance or leak old image path.
	reloadedWithText := Message{
		Role:        "user",
		Content:     "上一轮这张图讲什么？",
		Attachments: []Attachment{oldImg},
	}
	gotNativeHist := reloadedWithText.ModelTextWith(ModelTextOptions{
		AcceptsImages:    true,
		CanInspectImages: false,
		Historical:       true,
	})
	if gotNativeHist != "上一轮这张图讲什么？" {
		t.Fatalf("native vision historical message should keep clean text, got %q", gotNativeHist)
	}
	if strings.Contains(gotNativeHist, "inspect_image") || strings.Contains(gotNativeHist, "仅支持文本") {
		t.Fatalf("native vision historical message must never inject inspect_image hint: %q", gotNativeHist)
	}

	// 2. Native-vision model with reloaded image-only historical message keeps neutral placeholder.
	reloadedImgOnly := Message{
		Role:        "user",
		Attachments: []Attachment{oldImg},
	}
	gotNativeEmpty := reloadedImgOnly.ModelTextWith(ModelTextOptions{
		AcceptsImages: true,
		Historical:    true,
	})
	if gotNativeEmpty != ImagePlaceholder {
		t.Fatalf("reloaded image-only message = %q, want %q", gotNativeEmpty, ImagePlaceholder)
	}

	// 3. Text-only model: historical image attachment must NOT emit imperative inspect_image hint,
	// whereas current-turn image attachment DOES emit inspect_image hint.
	gotTextHist := reloadedWithText.ModelTextWith(ModelTextOptions{
		AcceptsImages:    false,
		CanInspectImages: true,
		Historical:       true,
	})
	if strings.Contains(gotTextHist, "inspect_image") || strings.Contains(gotTextHist, oldImg.Path) {
		t.Fatalf("text-only historical message must not prompt re-inspecting old image: %q", gotTextHist)
	}

	currentTextMsg := Message{
		Role:        "user",
		Content:     "看看新图",
		Attachments: []Attachment{newImg},
	}
	gotTextCurrent := currentTextMsg.ModelTextWith(ModelTextOptions{
		AcceptsImages:    false,
		CanInspectImages: true,
		Historical:       false,
	})
	if !strings.Contains(gotTextCurrent, newImg.Path) || !strings.Contains(gotTextCurrent, "inspect_image") {
		t.Fatalf("text-only current-turn message missing inspect_image guidance: %q", gotTextCurrent)
	}

	// 4. Text-only model when no vision model is configured: never suggest unavailable inspect_image.
	gotTextNoVision := currentTextMsg.ModelTextWith(ModelTextOptions{
		AcceptsImages:    false,
		CanInspectImages: false,
		Historical:       false,
	})
	if strings.Contains(gotTextNoVision, "inspect_image") {
		t.Fatalf("text-only without vision model must not suggest inspect_image: %q", gotTextNoVision)
	}
}
