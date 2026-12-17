package main

import (
	"context"
	"encoding/base64"
	"log"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unicode/utf16"
)

// toastScript shows a Windows notification through Windows PowerShell, which every Windows 10
// and 11 install has and which is registered to send notifications. The text comes in through
// environment variables and is XML-escaped, so nothing in it is run.
const toastScript = `
[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] > $null
[Windows.Data.Xml.Dom.XmlDocument, Windows.Data.Xml.Dom.XmlDocument, ContentType = WindowsRuntime] > $null
$title = [Security.SecurityElement]::Escape($env:CLAUDE_RELAY_TITLE)
$body = [Security.SecurityElement]::Escape($env:CLAUDE_RELAY_BODY)
$xml = New-Object Windows.Data.Xml.Dom.XmlDocument
$xml.LoadXml("<toast><visual><binding template='ToastGeneric'><text>$title</text><text>$body</text></binding></visual></toast>")
$app = '{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe'
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier($app).Show([Windows.UI.Notifications.ToastNotification]::new($xml))
`

func desktopNotify(title, body string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	units := utf16.Encode([]rune(toastScript))
	raw := make([]byte, 0, len(units)*2)
	for _, u := range units {
		raw = append(raw, byte(u), byte(u>>8))
	}
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden",
		"-EncodedCommand", base64.StdEncoding.EncodeToString(raw))
	cmd.Env = append(os.Environ(), "CLAUDE_RELAY_TITLE="+title, "CLAUDE_RELAY_BODY="+body)
	// CREATE_NO_WINDOW: no console window flashes up.
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if out, err := cmd.CombinedOutput(); err != nil {
		log.Printf("notification failed: %v %s", err, out)
	}
}
