// AUTO-GENERATED from dictionary-v1.json - DO NOT EDIT MANUALLY
// Run: node scripts/generate-dictionary.js

#pragma once
#include <string>
#include <vector>
#include <unordered_map>

namespace boom {

/**
 * BOOM Built-in Dictionary V1
 * Contains 299 common strings for optimal compression.
 * Indices 0-127 encode as single-byte varints.
 */
inline const std::vector<std::string>& getBoomDictionaryV1() {
    static const std::vector<std::string> dictionary = {
        "id",        "type",        "name",        "status",
        "data",        "value",        "key",        "code",
        "index",        "content",        "text",        "message",
        "error",        "result",        "success",        "created_at",
        "updated_at",        "timestamp",        "created",        "updated",
        "deleted_at",        "role",        "model",        "choices",
        "delta",        "finish_reason",        "usage",        "prompt_tokens",
        "completion_tokens",        "total_tokens",        "assistant",        "system",
        "object",        "logprobs",        "stop",        "stop_reason",
        "messages",        "user",        "items",        "total",
        "count",        "page",        "limit",        "offset",
        "meta",        "request",        "response",        "params",
        "headers",        "body",        "method",        "url",
        "path",        "query",        "token",        "email",
        "title",        "description",        "active",        "pending",
        "completed",        "failed",        "enabled",        "disabled",
        "loading",        "ready",        "version",        "source",
        "context",        "event",        "action",        "level",
        "user_id",        "session_id",        "request_id",        "username",
        "password",        "first_name",        "last_name",        "full_name",
        "display_name",        "avatar",        "profile",        "session",
        "access_token",        "refresh_token",        "expires_at",        "permissions",
        "roles",        "scope",        "verified",        "GET",
        "POST",        "PUT",        "DELETE",        "PATCH",
        "HEAD",        "OPTIONS",        "Content-Type",        "Authorization",
        "Accept",        "User-Agent",        "Cache-Control",        "application/json",
        "application/octet-stream",        "text/plain",        "text/html",        "X-Request-Id",
        "X-Correlation-Id",        "X-Api-Key",        "started_at",        "ended_at",
        "start_date",        "end_date",        "date",        "time",
        "datetime",        "year",        "month",        "day",
        "hour",        "minute",        "second",        "has_more",
        "next",        "previous",        "cursor",        "next_cursor",
        "prev_cursor",        "page_size",        "page_count",        "total_count",
        "per_page",        "list",        "array",        "records",
        "entries",        "rows",        "columns",        "fields",
        "values",        "tags",        "categories",        "groups",
        "children",        "parent",        "ancestors",        "descendants",
        "price",        "amount",        "quantity",        "currency",
        "discount",        "tax",        "subtotal",        "order",
        "payment",        "shipping",        "billing",        "address",
        "product",        "file",        "files",        "filename",
        "size",        "mime_type",        "extension",        "format",
        "directory",        "folder",        "events",        "category",
        "label",        "properties",        "device",        "browser",
        "os",        "platform",        "locale",        "timezone",
        "country",        "city",        "config",        "settings",
        "options",        "preferences",        "features",        "environment",
        "debug",        "verbose",        "production",        "development",
        "metric",        "metrics",        "stats",        "analytics",
        "min",        "max",        "avg",        "sum",
        "p50",        "p90",        "p95",        "p99",
        "latency",        "throughput",        "rate",        "errors",
        "warnings",        "exception",        "stack",        "trace",
        "cause",        "reason",        "details",        "error_code",
        "error_message",        "error_type",        "not_found",        "unauthorized",
        "forbidden",        "tool",        "tools",        "tool_calls",
        "function",        "function_call",        "arguments",        "stream",
        "chunk",        "embedding",        "embeddings",        "temperature",
        "top_p",        "max_tokens",        "input_tokens",        "output_tokens",
        "system_fingerprint",        "node",        "edges",        "pageInfo",
        "hasNextPage",        "hasPreviousPage",        "startCursor",        "endCursor",
        "string",        "number",        "boolean",        "integer",
        "float",        "null",        "undefined",        "binary",
        "base64",        "json",        "xml",        "html",
        "notification",        "notifications",        "channel",        "read",
        "unread",        "priority",        "uuid",        "ref",
        "reference",        "link",        "links",        "image",
        "images",        "document",        "documents",        "attachment",
        "attachments",        "public",        "private",        "visible",
        "hidden",        "sort",        "filter",        "search",
        "asc",        "desc",        "ascending",        "descending",
        "info",        "warning",        "fatal",        "host",
        "port",        "protocol",        "domain",        "duration",
        "timeout",        "retry",        "retries",        "cache",
        "cached",        "compress",        "compressed",
    };
    return dictionary;
}

/**
 * Fast lookup map for O(1) string-to-index conversion
 */
inline const std::unordered_map<std::string, size_t>& getDictionaryLookup() {
    static const std::unordered_map<std::string, size_t> lookup = []() {
        std::unordered_map<std::string, size_t> m;
        const auto& dict = getBoomDictionaryV1();
        m.reserve(dict.size());
        for (size_t i = 0; i < dict.size(); ++i) {
            m[dict[i]] = i;
        }
        return m;
    }();
    return lookup;
}

} // namespace boom
