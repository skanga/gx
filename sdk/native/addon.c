//go:build gxnode && (darwin || linux) && cgo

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
    int descriptors[6];
    int count = gxStartCore(config, descriptors);
    free(config);
    napi_status status = count < 0 ? napi_generic_failure :
        napi_create_array_with_length(env, count, &result);
    for (int i = 0; i < count && status == napi_ok; ++i) {
        napi_value fd;
        status = napi_create_int32(env, descriptors[i], &fd);
        if (status == napi_ok) status = napi_set_element(env, result, i, fd);
    }
    if (status != napi_ok) {
        for (int i = 0; i < count; ++i) close(descriptors[i]);
        napi_throw_error(env, NULL, "cannot start gx core");
        return NULL;
    }
    return result;
}

NAPI_MODULE_INIT() {
    napi_value version;
    if (napi_create_uint32(env, 3, &version) != napi_ok ||
        napi_set_named_property(env, exports, "libgxApiVersion", version) != napi_ok) return NULL;
    napi_property_descriptor prop = {.utf8name = "openCore", .method = open_core};
    if (napi_define_properties(env, exports, 1, &prop) != napi_ok) return NULL;
    return exports;
}
