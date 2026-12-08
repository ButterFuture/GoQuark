package device

import "testing"

func TestSessionUA(t *testing.T) {
	const want = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) quark-cloud-drive/3.24.0 Chrome/112.0.5615.165 Electron/24.1.3.8 Safari/537.36 Channel/pckk_information_ch"
	if SessionUA != want {
		t.Errorf("SessionUA=%q", SessionUA)
	}
}
