package web

import (
	"strings"
	"testing"
)

func TestHTMLMailIsVisibleWithoutScript(t *testing.T) {
	if !strings.Contains(htmlTplSrc, `<noscript><style>#email-frame { visibility: visible !important; }</style></noscript>`) {
		t.Fatal("the HTML mail frame stays hidden when the script does not run")
	}
}
