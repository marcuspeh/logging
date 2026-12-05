"""logging-sdk: producer-side Python client for the centralised logging service.

Mirrors the Go SDK (sdk/go). Log events are serialised to JSON and
published to a Kafka topic consumed by the logging-backend service.

The correlation id is read from the module-level
:data:`log_id_var` contextvar (``LOG_ID_KEY = "log_id"``), matching the
Go SDK's constant.
"""

from .levels import Level, ParseLevel
from .client import (
    Client,
    Stats,
    current_log_id,
    log_id_var,
    new_log_id,
    truncate_message,
    LOG_ID_KEY,
    MAX_MESSAGE_CHARS,
    TRUNCATION_SUFFIX,
)
from .producer import Producer, ConfluentProducer
from .handler import LoggingHandler

__all__ = [
    "Client",
    "ConfluentProducer",
    "Level",
    "LOG_ID_KEY",
    "LoggingHandler",
    "MAX_MESSAGE_CHARS",
    "ParseLevel",
    "Producer",
    "Stats",
    "TRUNCATION_SUFFIX",
    "current_log_id",
    "log_id_var",
    "new_log_id",
    "truncate_message",
]