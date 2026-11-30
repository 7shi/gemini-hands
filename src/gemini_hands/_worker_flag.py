"""Argv flag for the frozen Code Mode worker.

This module stays dependency-free. Importing ``gemini_hands`` must not pull in
the CLI, because a frozen worker process imports this flag before it decides
whether to stay isolated.
"""

WORKER_FLAG = "--gemini-hands-code-worker"
