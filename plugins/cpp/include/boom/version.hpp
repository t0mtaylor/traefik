// BOOM library version
// This is automatically updated by the release workflow.
#pragma once

#define BOOM_VERSION "1.0.0"
#define BOOM_VERSION_MAJOR 1
#define BOOM_VERSION_MINOR 0
#define BOOM_VERSION_PATCH 0

namespace boom {
    inline const char* version() { return BOOM_VERSION; }
}
