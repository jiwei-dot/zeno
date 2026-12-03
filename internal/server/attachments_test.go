package server

import (
	"context"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/driver"
	"github.com/jiwei/agent-sandbox/internal/model"
)

func TestSafeUploadName(t *testing.T) {
	if got := safeUploadName("../etc/passwd"); got != "passwd" {
		t.Fatalf("got %q", got)
	}
	if got := safeUploadName("笔记.txt"); got != "笔记.txt" {
		t.Fatalf("got %q", got)
	}
	if safeUploadName(".") != "" || safeUploadName("") != "" {
		t.Fatal("empty names should be rejected")
	}
}

func TestPlaceAttachmentWritesTextAndBinary(t *testing.T) {
	drv := driver.NewMockDriver(config.Config{DataDir: t.TempDir()})
	sb := &model.Sandbox{UserID: "alice"}
	ctx := context.Background()

	textPath, err := placeAttachment(ctx, drv, sb, "笔记.txt", []byte("你好\n"))
	if err != nil {
		t.Fatal(err)
	}
	if textPath != "/workspace/uploads/笔记.txt" {
		t.Fatalf("path %s", textPath)
	}
	got, err := drv.ReadFile(ctx, sb, model.FileReadRequest{Path: "uploads/笔记.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Content != "你好\n" {
		t.Fatalf("content %q", got.Content)
	}

	raw := []byte{0xff, 0xd8, 0xff, 0x00, 0x11}
	binPath, err := placeAttachment(ctx, drv, sb, "photo.jpg", raw)
	if err != nil {
		t.Fatal(err)
	}
	if binPath != "/workspace/uploads/photo.jpg" {
		t.Fatalf("path %s", binPath)
	}
	gotBin, err := drv.ReadFile(ctx, sb, model.FileReadRequest{Path: "uploads/photo.jpg"})
	if err != nil {
		t.Fatal(err)
	}
	if gotBin.Content != string(raw) {
		t.Fatalf("binary %v", []byte(gotBin.Content))
	}
}
