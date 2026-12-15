"""Client for the Mercury Service API: published assistants (mk- keys) and flows (mf- keys)."""

from .client import Assistant, ChatStream, EventStream, Flows, FlowStream, Mercury
from .errors import MercuryError
from .sse import SSEMessage, SSEParser, iter_sse

__version__ = "0.1.0"

__all__ = [
    "Mercury",
    "MercuryError",
    "Assistant",
    "Flows",
    "EventStream",
    "ChatStream",
    "FlowStream",
    "SSEMessage",
    "SSEParser",
    "iter_sse",
    "__version__",
]
