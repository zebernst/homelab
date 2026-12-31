import os

# The server reads these when it is imported
os.environ |= {"MCP_TOKEN": "test", "CALENDAR_TIMEZONE": "America/Chicago"}
