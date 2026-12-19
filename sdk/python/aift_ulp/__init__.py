"""Native ULP-002 / Federation MCP client SDK."""

from .client import (
    AiftError,
    AiftUlpClient,
    PendingAuthorization,
    ToolError,
    discover,
    pkce_pair,
)

__version__ = "0.1.0"
__all__ = [
    "AiftError",
    "AiftUlpClient",
    "PendingAuthorization",
    "ToolError",
    "discover",
    "pkce_pair",
    "__version__",
]