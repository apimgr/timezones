package overlay

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseSAMReply(t *testing.T) {
	reply := parseSAMReply(`SESSION STATUS RESULT=OK MESSAGE="ready now"`)
	if reply == nil || reply.command != "SESSION" || reply.action != "STATUS" || reply.values["RESULT"] != "OK" || reply.values["MESSAGE"] != "ready now" {
		t.Fatalf("unexpected reply: %#v", reply)
	}
}

func TestSAMEepsiteUsesPersistentKeyAndSeparateSockets(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	commands := make(chan string, 3)
	keyBytes := make([]byte, 387)
	for index := range keyBytes {
		keyBytes[index] = byte(index)
	}
	keyBytes[385], keyBytes[386] = 0, 0
	private := base64.NewEncoding(i2pBase64).EncodeToString(keyBytes)
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		for count := 0; count < 3; count++ {
			connection, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				if _, readErr := reader.ReadString('\n'); readErr != nil {
					return
				}
				_, _ = fmt.Fprintln(conn, "HELLO REPLY RESULT=OK VERSION=3.3")
				command, readErr := reader.ReadString('\n')
				if readErr != nil {
					return
				}
				command = strings.TrimSpace(command)
				commands <- command
				switch {
				case strings.HasPrefix(command, "DEST GENERATE "):
					_, _ = fmt.Fprintf(conn, "DEST REPLY PUB=public-key PRIV=%s SIGNATURE_TYPE=7\n", private)
				case strings.HasPrefix(command, "SESSION CREATE "):
					_, _ = fmt.Fprintln(conn, "SESSION STATUS RESULT=OK")
				case strings.HasPrefix(command, "STREAM FORWARD "):
					_, _ = fmt.Fprintln(conn, "STREAM STATUS RESULT=OK")
				}
				_, _ = io.Copy(io.Discard, reader)
			}(connection)
		}
	}()
	root := overlayTempDir(t)
	paths := Paths{Config: filepath.Join(root, "config"), Data: filepath.Join(root, "data"), Logs: filepath.Join(root, "logs")}
	backend, err := allocateLoopbackListener()
	if err != nil {
		t.Fatal(err)
	}
	service, err := startSAMEepsite(context.Background(), DefaultI2PConfig(), listener.Addr().String(), paths, backend, "sam", nil)
	if err != nil {
		t.Fatal(err)
	}
	if service.address == "" || service.provider != "sam" {
		t.Fatalf("eepsite service = %+v", service)
	}
	keyPath := filepath.Join(paths.Data, "i2p", "site", "site-keys.dat")
	info, err := os.Stat(keyPath)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("destination key stat = %v, %v", info, err)
	}
	key, err := os.ReadFile(keyPath)
	if err != nil || strings.TrimSpace(string(key)) != private {
		t.Fatal("destination key was not persisted")
	}
	var observed []string
	for index := 0; index < 3; index++ {
		select {
		case command := <-commands:
			observed = append(observed, command)
		case <-time.After(time.Second):
			t.Fatal("SAM command did not arrive")
		}
	}
	if !strings.HasPrefix(observed[0], "DEST GENERATE SIGNATURE_TYPE=7") || !strings.Contains(observed[1], "SESSION CREATE STYLE=STREAM") || !strings.Contains(observed[2], "STREAM FORWARD") || !strings.Contains(observed[2], "SILENT=true") {
		t.Fatalf("SAM command sequence = %#v", observed)
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-serverDone:
	case <-time.After(time.Second):
		t.Fatal("SAM mock did not shut down")
	}
}

func TestI2PKeyReuseAndInvalidKey(t *testing.T) {
	root := overlayTempDir(t)
	path := filepath.Join(root, "site-keys.dat")
	if err := os.WriteFile(path, []byte("invalid-key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrCreateI2PKey(context.Background(), "127.0.0.1:7656", path, 7); err == nil {
		t.Fatal("invalid persisted key accepted")
	}
	if _, err := loadOrCreateI2PKey(context.Background(), "127.0.0.1:1", path, 7); err == nil {
		t.Fatal("invalid key unexpectedly triggered generation")
	}
}

func TestI2PAddressUsesDestinationBytes(t *testing.T) {
	destination := make([]byte, 387)
	for i := range destination {
		destination[i] = byte(i)
	}
	destination[385], destination[386] = 0, 0
	priv := base64.NewEncoding(i2pBase64).EncodeToString(destination)
	got, err := i2pAddress(priv)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(destination)
	want := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])) + ".b32.i2p"
	if got != want {
		t.Fatalf("address = %q, want %q", got, want)
	}
}
