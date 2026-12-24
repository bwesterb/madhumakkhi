idf_component_register(SRCS "main.c" "radio.c" "verify.c" "zehnder.c"
    EMBED_FILES "ota.pub"
    EMBED_TXTFILES "index.html"
    PRIV_REQUIRES app_update esp_driver_gpio esp_driver_spi esp_event
                  esp_http_server esp_netif esp_timer esp_wifi nvs_flash)
target_compile_options(${COMPONENT_LIB} PRIVATE -Wall -Wextra -Werror)
idf_component_get_property(mbedtls mbedtls COMPONENT_DIR)
set_source_files_properties(verify.c PROPERTIES COMPILE_OPTIONS -Wno-unused-function INCLUDE_DIRECTORIES
    "${mbedtls}/mbedtls/tf-psa-crypto/drivers/pqcp/mldsa-native/mldsa")
