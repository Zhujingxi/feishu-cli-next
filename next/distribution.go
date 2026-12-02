package next

import (
	"context"
	"os"
	"strings"

	"github.com/larksuite/cli/extension/transport"
)

type distribution struct{}

var _ transport.DistributionProvider = distribution{}

func (distribution) Name() string { return "feishu-cli-next" }

func (distribution) ResolveInterceptor(context.Context) transport.Interceptor { return nil }

func (distribution) ResolveManifestURL(context.Context) string {
	if url := strings.TrimSpace(os.Getenv("FEISHU_NEXT_MANIFEST_URL")); url != "" {
		return url
	}
	return "https://github.com/Zhujingxi/feishu-cli-next/releases/latest/download/manifest.json"
}
