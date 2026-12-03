"""Run the Ogham MCP app over stdio without `ogham serve`'s startup checks.

Used by TestLiveSidecar in CI: negotiating a protocol and listing tools need
no database or embedding provider, and `ogham serve` refuses to start
without both. Mirrors SERVE_CODE in the Python repo's scripts/mcp_smoke.py.
"""

import ogham.server  # noqa: F401  -- registers the tools on the app
from ogham.app import mcp

mcp.run(transport="stdio", show_banner=False)
