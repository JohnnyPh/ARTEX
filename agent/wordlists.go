package agent

// bundledWordlistBlock is code-owned so an older or customized DB prompt cannot
// send a sandboxed agent back to the panel-only /app/skills path.
func bundledWordlistBlock() string {
	return "\n\n**Bundled discovery wordlists**: ffuf and the curated lists are available in this runtime at `/opt/wordlists/`: `common.txt`, `api.txt`, `subdomains.txt`, and `params.txt`. Use these paths instead of `/app/skills/...`; pass `-ic` so ffuf ignores comment lines."
}
