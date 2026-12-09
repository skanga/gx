//go:build gxnode && linux && cgo

#include <node_api.h>
#include <stdlib.h>
#include <unistd.h>
#include "_cgo_export.h"

static napi_value open_core(napi_env env, napi_callback_info info) {
    size_t argc = 1, size = 0;
    napi_value arg, result;
    if (napi_get_cb_info(env, info, &argc, &arg, NULL, NULL) != napi_ok ||
        argc != 1 || napi_get_value_string_utf8(env, arg, NULL, 0, &size) != napi_ok ||
        size > 1048576) {
        napi_throw_type_error(env, NULL, "expected a JSON configuration string up to 1 MiB");
        return NULL;
    }
    char *config = malloc(size + 1);
    if (!config || napi_get_value_string_utf8(env, arg, config, size + 1, &size) != napi_ok) {
        free(config);
        napi_throw_error(env, NULL, "cannot read gx configuration");
        return NULL;
    }
    int read_fd = -1;
    int write_fd = gxStartCore(config, &read_fd);
    free(config);
    napi_value input, output;
    if (write_fd < 0 || napi_create_array_with_length(env, 2, &result) != napi_ok ||
        napi_create_int32(env, read_fd, &output) != napi_ok ||
        napi_create_int32(env, write_fd, &input) != napi_ok ||
        napi_set_element(env, result, 0, output) != napi_ok ||
        napi_set_element(env, result, 1, input) != napi_ok) {
        if (write_fd >= 0) close(write_fd);
        if (read_fd >= 0) close(read_fd);
        napi_throw_error(env, NULL, "cannot start gx core");
        return NULL;
    }
    return result;
}

NAPI_MODULE_INIT() {
    napi_property_descriptor prop = {.utf8name = "openCore", .method = open_core};
    if (napi_define_properties(env, exports, 1, &prop) != napi_ok) return NULL;
    return exports;
}
