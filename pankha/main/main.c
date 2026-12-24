// Controls a Zehnder ComfoFan over 868 MHz; HTTP on port 80. See README.md.
#include <stdlib.h>
#include <string.h>

#include "esp_app_desc.h"
#include "esp_event.h"
#include "esp_http_server.h"
#include "esp_log.h"
#include "esp_netif.h"
#include "esp_ota_ops.h"
#include "esp_system.h"
#include "esp_timer.h"
#include "esp_wifi.h"
#include "freertos/FreeRTOS.h"
#include "freertos/queue.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "lwip/sockets.h"
#include "nvs.h"
#include "nvs_flash.h"
#include "radio.h"
#include "verify.h"
#include "zehnder.h"

#define POLL_S 30
#define PAIR_S 300
#define LOW 30             // %: speed 1
#define ALONE_S (2 * 3600) // faster than low for this long without serf: back to low
#define OFFLINE_REBOOT_S 900
#define KEEPALIVE_S 60 // /events: say something at least this often
#define WATCHERS 4

static const char *TAG = "pankha";

static SemaphoreHandle_t lock; // radio and everything below
static struct pairing pairing;
static portMUX_TYPE state_mux = portMUX_INITIALIZER_UNLOCKED; // for the next three
static struct fan_state state;
static int64_t seen;     // when state was read, 0: never
static uint32_t changes; // counts changes of state
static unsigned missed;  // polls without an answer, since boot
static bool radio_ok, pair_now;
static volatile uint32_t serf_at; // when serf was last listening

static nvs_handle_t nvs;
static volatile int64_t online_at; // 0 while online

static TaskHandle_t events;
static QueueHandle_t newcomers; // struct watcher
enum { CHANGED = 1, NEWCOMER = 2 }; // what events_task is notified of

static int64_t now_s(void) { return esp_timer_get_time() / 1000000; }

// Takes in what the fan said, and tells the watchers if it changed.
static void heard(const struct fan_state *s)
{
    taskENTER_CRITICAL(&state_mux);
    bool changed = !seen || s->speed != state.speed || s->percent != state.percent || s->timer != state.timer;
    state = *s;
    seen = esp_timer_get_time();
    changes += changed;
    taskEXIT_CRITICAL(&state_mux);
    if (changed)
        xTaskNotify(events, CHANGED, eSetBits);
}

static void radio_task(void *arg)
{
    (void)arg;
    int64_t next = 0, low_at = 0;
    for (;;) {
        xSemaphoreTake(lock, portMAX_DELAY);
        if (pair_now) {
            ESP_LOGI(TAG, "pairing");
            pair_now = false;
            if (zehnder_pair(&pairing, PAIR_S)) {
                ESP_ERROR_CHECK(nvs_set_blob(nvs, "pairing", &pairing, sizeof pairing));
                ESP_ERROR_CHECK(nvs_commit(nvs));
                ESP_LOGI(TAG, "paired with %02x on %08lx", pairing.fan, (unsigned long)pairing.net);
            } else
                ESP_LOGW(TAG, "pairing failed");
            next = 0;
        }
        if (pairing.net && now_s() >= next) {
            struct fan_state s;
            if (zehnder_query(&s)) {
                if (s.speed != state.speed || s.percent != state.percent)
                    ESP_LOGI(TAG, "speed %u, %u%%%s", s.speed, s.percent, s.timer ? ", on a timer" : "");
                heard(&s);
                // serf (madhumakkhi) decides how long the fan runs fast; if it's gone, we do
                if (s.percent <= LOW)
                    low_at = now_s();
                else if (now_s() - low_at > ALONE_S && now_s() - serf_at > ALONE_S) {
                    ESP_LOGW(TAG, "fast for long, and no word from serf: back to low");
                    if (zehnder_set(1, 0, &s))
                        heard(&s);
                }
            } else {
                missed++;
                ESP_LOGW(TAG, "no answer from the fan");
            }
            next = now_s() + POLL_S;
        }
        // Another remote on our network may just have changed something
        if (zehnder_overhear(0))
            next = now_s() + 1;
        xSemaphoreGive(lock);
        radio_idle(1000); // without the lock, so that requests needn't wait

        if (online_at && now_s() - online_at > OFFLINE_REBOOT_S)
            esp_restart();
    }
}

// Anyone on the network may use us, but other websites may not through a visitor's
// browser: those send along where a POST comes from.
static bool allowed(httpd_req_t *r)
{
    static const char *const ours[] = {"http://10.0.20.19", "http://pankha",
                                       "http://pankha.lan.sw.w-nz.com"};
    char origin[48];
    esp_err_t e = httpd_req_get_hdr_value_str(r, "Origin", origin, sizeof origin);
    if (e == ESP_ERR_NOT_FOUND)
        return true;
    for (size_t i = 0; !e && i < sizeof ours / sizeof *ours; i++)
        if (!strcmp(origin, ours[i]))
            return true;
    httpd_resp_send_err(r, HTTPD_403_FORBIDDEN, "not from another website");
    return false;
}

#define STATUS_LEN 320

static void status(char b[STATUS_LEN])
{
    taskENTER_CRITICAL(&state_mux);
    struct fan_state s = state;
    int64_t at = seen;
    uint32_t n = changes;
    taskEXIT_CRITICAL(&state_mux);
    wifi_ap_record_t ap = {0};
    esp_wifi_sta_get_ap_info(&ap);
    snprintf(b, STATUS_LEN,
             "{\"n\":%lu,\"speed\":%u,\"percent\":%u,\"timer\":%s,\"age\":%lld,\"missed\":%u,"
             "\"paired\":%s,\"radio\":%s,\"dr\":%s,\"rssi\":%d,\"uptime\":%lld,\"heap\":%lu,\"version\":\"%s\"}\n",
             (unsigned long)n, s.speed, s.percent, s.timer ? "true" : "false",
             at ? (esp_timer_get_time() - at) / 1000000 : -1LL, missed,
             pairing.net ? "true" : "false", radio_ok ? "true" : "false",
             radio_wired() ? "true" : "false", ap.rssi, now_s(),
             (unsigned long)esp_get_minimum_free_heap_size(), esp_app_get_description()->version);
}

static esp_err_t send_status(httpd_req_t *r)
{
    char b[STATUS_LEN];
    status(b);
    httpd_resp_set_type(r, "application/json");
    return httpd_resp_sendstr(r, b);
}

// Those listening on /events: they get the status as a line at once, on every change,
// and every KEEPALIVE_S.
struct watcher {
    httpd_req_t *r;
    bool serf;
};

static void drop(const struct watcher *w)
{
    httpd_handle_t srv = w->r->handle;
    int fd = httpd_req_to_sockfd(w->r);
    httpd_req_async_handler_complete(w->r);
    httpd_sess_trigger_close(srv, fd);
}

static void events_task(void *arg)
{
    (void)arg;
    static struct watcher ws[WATCHERS]; // oldest first
    size_t n = 0;
    int64_t due = 0; // the next keepalive
    for (;;) {
        int64_t wait = due - esp_timer_get_time();
        uint32_t why = 0;
        xTaskNotifyWait(0, UINT32_MAX, &why, wait > 0 ? pdMS_TO_TICKS(wait / 1000) + 1 : 0);
        bool all = why & CHANGED || esp_timer_get_time() >= due;
        if (all)
            due = esp_timer_get_time() + KEEPALIVE_S * 1000000LL;
        size_t old = n;
        struct watcher w;
        while (xQueueReceive(newcomers, &w, 0)) {
            // serf listens once: if it's back, its old connection is dead. Others
            // make room, the oldest first, but serf stays.
            size_t out = 0;
            while (out < n && ws[out].serf != w.serf)
                out++;
            if (out < n && (w.serf || n == WATCHERS)) {
                drop(&ws[out]);
                memmove(ws + out, ws + out + 1, (--n - out) * sizeof *ws);
                old -= out < old;
            } else if (n == WATCHERS) { // for serf: the oldest
                drop(&ws[0]);
                memmove(ws, ws + 1, --n * sizeof *ws);
                old -= old > 0;
            }
            ws[n++] = w;
        }
        char b[STATUS_LEN];
        status(b);
        size_t kept = 0;
        for (size_t i = 0; i < n; i++) {
            bool tell = all || i >= old; // a newcomer's first line is for it alone
            if (tell && httpd_resp_sendstr_chunk(ws[i].r, b)) {
                drop(&ws[i]);
                continue;
            }
            if (tell && ws[i].serf)
                serf_at = now_s();
            ws[kept++] = ws[i];
        }
        n = kept;
    }
}

static esp_err_t get_page(httpd_req_t *r)
{
    extern const char page[] asm("_binary_index_html_start");
    httpd_resp_set_hdr(r, "Content-Security-Policy",
                       "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; "
                       "connect-src 'self'; img-src data:; frame-ancestors 'none'");
    httpd_resp_set_hdr(r, "Cache-Control", "no-cache");
    return httpd_resp_sendstr(r, page);
}

static esp_err_t get_status(httpd_req_t *r)
{
    return send_status(r);
}

static esp_err_t get_events(httpd_req_t *r)
{
    char q[8];
    struct watcher w = {.serf = !httpd_req_get_url_query_str(r, q, sizeof q) && !strcmp(q, "serf")};
    int one = 1;
    setsockopt(httpd_req_to_sockfd(r), IPPROTO_TCP, TCP_NODELAY, &one, sizeof one);
    httpd_resp_set_type(r, "application/x-ndjson");
    if (httpd_req_async_handler_begin(r, &w.r))
        return ESP_ERR_NO_MEM;
    if (!xQueueSend(newcomers, &w, 0)) {
        httpd_req_async_handler_complete(w.r);
        return ESP_FAIL;
    }
    xTaskNotify(events, NEWCOMER, eSetBits);
    return ESP_OK;
}

static esp_err_t get_frames(httpd_req_t *r)
{
    char *b = malloc(4096);
    if (!b)
        return ESP_ERR_NO_MEM;
    xSemaphoreTake(lock, portMAX_DELAY);
    size_t n = zehnder_trace(b, 4096);
    xSemaphoreGive(lock);
    httpd_resp_set_type(r, "text/plain");
    esp_err_t e = httpd_resp_send(r, b, n);
    free(b);
    return e;
}

// Reads a number from the query string; def if absent, -1 if invalid.
static int arg(httpd_req_t *r, const char *key, int def, int max)
{
    char q[64], v[8], *end;
    if (httpd_req_get_url_query_str(r, q, sizeof q) || httpd_query_key_value(q, key, v, sizeof v))
        return def;
    long n = strtol(v, &end, 10);
    return *v && !*end && n >= 0 && n <= max ? n : -1;
}

static esp_err_t post_speed(httpd_req_t *r)
{
    if (!allowed(r))
        return ESP_OK;
    int speed = arg(r, "speed", 0, 4), timer = arg(r, "timer", 0, 255);
    int percent = arg(r, "percent", 0, 100);
    if (speed < 0 || timer < 0 || percent < 0 || !speed == !percent ||
        (percent && (percent < 20 || timer)))
        return httpd_resp_send_err(r, HTTPD_400_BAD_REQUEST,
                                   "speed=1-4 [timer=0-255], or percent=20-100");
    xSemaphoreTake(lock, portMAX_DELAY);
    struct fan_state s;
    bool ok = pairing.net && (percent ? zehnder_set_percent(percent, &s) : zehnder_set(speed, timer, &s));
    if (ok)
        heard(&s);
    xSemaphoreGive(lock);
    ESP_LOGI(TAG, "set speed %d, timer %d, percent %d: %s", speed, timer, percent, ok ? "ok" : "no answer");
    if (!ok)
        return httpd_resp_send_err(r, HTTPD_500_INTERNAL_SERVER_ERROR, "no answer from the fan");
    return send_status(r);
}

static esp_err_t post_pair(httpd_req_t *r)
{
    if (!allowed(r))
        return ESP_OK;
    pair_now = true;
    return httpd_resp_sendstr(r, "pairing: switch the fan's power off for 10 s and back on\n");
}

static void reboot(void *arg)
{
    (void)arg;
    esp_restart();
}

// Reads exactly n bytes of the request's body.
static bool read_body(httpd_req_t *r, uint8_t *b, size_t n)
{
    while (n) {
        int got = httpd_req_recv(r, (char *)b, n);
        if (got == HTTPD_SOCK_ERR_TIMEOUT)
            continue;
        if (got <= 0)
            return false;
        b += got;
        n -= got;
    }
    return true;
}

// Body: ML-DSA-44 signature | time (4 bytes, big endian) | image, see tools/sign.go.
// The time must be later than that of the last update, against replays.
// Returns NULL, or what's wrong.
static const char *update(httpd_req_t *r, uint8_t b[4096], uint8_t sig[SIG_LEN])
{
    extern const uint8_t pk[] asm("_binary_ota_pub_start");
    const esp_partition_t *part = esp_ota_get_next_update_partition(NULL);
    uint8_t t[4];
    uint32_t last = 0;

    if (r->content_len <= SIG_LEN + sizeof t || !read_body(r, sig, SIG_LEN) ||
        !read_body(r, t, sizeof t))
        return "too short";
    uint32_t signed_at = (uint32_t)t[0] << 24 | t[1] << 16 | t[2] << 8 | t[3];
    nvs_get_u32(nvs, "signed", &last);
    if (signed_at <= last)
        return "not newer than the last update";

    struct verify *v = verify_begin(pk, "pankha ota");
    if (!v)
        return "no memory";
    verify_update(v, t, sizeof t);
    esp_ota_handle_t ota;
    if (esp_ota_begin(part, OTA_WITH_SEQUENTIAL_WRITES, &ota)) {
        verify_end(v, sig);
        return "can't write";
    }
    bool ok = true;
    for (size_t left = r->content_len - SIG_LEN - sizeof t; left && ok;) {
        size_t n = left < 4096 ? left : 4096;
        ok = read_body(r, b, n) && !esp_ota_write(ota, b, n);
        verify_update(v, b, n);
        left -= n;
    }
    int64_t start = esp_timer_get_time();
    bool valid = verify_end(v, sig);
    ESP_LOGI(TAG, "update: signature %s, %lld ms, %u bytes of stack left",
             valid ? "ok" : "WRONG", (esp_timer_get_time() - start) / 1000,
             (unsigned)uxTaskGetStackHighWaterMark(NULL));
    if (!ok || !valid) {
        esp_ota_abort(ota);
        return ok ? "wrong signature" : "can't read or write";
    }
    if (esp_ota_end(ota) || esp_ota_set_boot_partition(part)) // checks the image
        return "not a valid image";
    if (nvs_set_u32(nvs, "signed", signed_at) || nvs_commit(nvs))
        ESP_LOGE(TAG, "can't store the update's time");
    return NULL;
}

static esp_err_t post_ota(httpd_req_t *r)
{
    if (!allowed(r))
        return ESP_OK;
    uint8_t *b = malloc(4096), *sig = malloc(SIG_LEN);
    const char *wrong = b && sig ? update(r, b, sig) : "no memory";
    free(b);
    free(sig);
    if (wrong) {
        ESP_LOGW(TAG, "update refused: %s", wrong);
        return httpd_resp_send_err(r, HTTPD_400_BAD_REQUEST, wrong);
    }
    esp_timer_handle_t t;
    esp_timer_create_args_t a = {.callback = reboot};
    if (!esp_timer_create(&a, &t))
        esp_timer_start_once(t, 1000000);
    return httpd_resp_sendstr(r, "ok, rebooting\n");
}

static void on_net(void *arg, esp_event_base_t base, int32_t id, void *data)
{
    (void)arg;
    if (base == IP_EVENT && id == IP_EVENT_STA_GOT_IP) {
        ESP_LOGI(TAG, "online: " IPSTR, IP2STR(&((ip_event_got_ip_t *)data)->ip_info.ip));
        online_at = 0;
        esp_ota_mark_app_valid_cancel_rollback(); // new firmware can be updated again: keep it
    } else if (base == WIFI_EVENT && id == WIFI_EVENT_STA_DISCONNECTED) {
        ESP_LOGW(TAG, "WiFi lost (%d)", ((wifi_event_sta_disconnected_t *)data)->reason);
        if (!online_at)
            online_at = now_s() + 1;
        esp_wifi_connect();
    } else if (base == WIFI_EVENT && id == WIFI_EVENT_STA_START)
        esp_wifi_connect();
}

static void start_wifi(void)
{
    wifi_config_t c = {.sta.threshold.authmode = WIFI_AUTH_WPA2_PSK,
                       .sta.scan_method = WIFI_ALL_CHANNEL_SCAN,
                       .sta.sort_method = WIFI_CONNECT_AP_BY_SIGNAL};
    size_t n = sizeof c.sta.ssid, m = sizeof c.sta.password;
    if (nvs_get_str(nvs, "ssid", (char *)c.sta.ssid, &n) ||
        nvs_get_str(nvs, "psk", (char *)c.sta.password, &m))
        ESP_LOGE(TAG, "no WiFi settings in NVS");

    ESP_ERROR_CHECK(esp_netif_init());
    ESP_ERROR_CHECK(esp_event_loop_create_default());
    esp_netif_set_hostname(esp_netif_create_default_wifi_sta(), "pankha");
    ESP_ERROR_CHECK(esp_event_handler_register(WIFI_EVENT, ESP_EVENT_ANY_ID, on_net, NULL));
    ESP_ERROR_CHECK(esp_event_handler_register(IP_EVENT, IP_EVENT_STA_GOT_IP, on_net, NULL));
    wifi_init_config_t init = WIFI_INIT_CONFIG_DEFAULT();
    ESP_ERROR_CHECK(esp_wifi_init(&init));
    ESP_ERROR_CHECK(esp_wifi_set_storage(WIFI_STORAGE_RAM));
    ESP_ERROR_CHECK(esp_wifi_set_mode(WIFI_MODE_STA));
    ESP_ERROR_CHECK(esp_wifi_set_config(WIFI_IF_STA, &c));
    online_at = now_s() + 1;
    ESP_ERROR_CHECK(esp_wifi_start());
    ESP_ERROR_CHECK(esp_wifi_set_ps(WIFI_PS_NONE));
}

void app_main(void)
{
    ESP_ERROR_CHECK(nvs_flash_init());
    ESP_ERROR_CHECK(nvs_open("pankha", NVS_READWRITE, &nvs));

    lock = xSemaphoreCreateMutex();
    radio_ok = radio_init();
    ESP_LOGI(TAG, "radio %s", radio_ok ? "ok" : "DOESN'T ANSWER");
    size_t n = sizeof pairing;
    if (nvs_get_blob(nvs, "pairing", &pairing, &n) || n != sizeof pairing)
        pairing = (struct pairing){0};
    if (pairing.net)
        zehnder_use(&pairing);

    newcomers = xQueueCreate(WATCHERS, sizeof(struct watcher));
    xTaskCreate(events_task, "events", 4096, NULL, 4, &events);
    start_wifi();
    httpd_handle_t srv;
    httpd_config_t hc = HTTPD_DEFAULT_CONFIG();
    hc.stack_size = 8192;
    hc.lru_purge_enable = true;
    ESP_ERROR_CHECK(httpd_start(&srv, &hc));
    const httpd_uri_t uris[] = {
        {.uri = "/", .method = HTTP_GET, .handler = get_page},
        {.uri = "/status", .method = HTTP_GET, .handler = get_status},
        {.uri = "/events", .method = HTTP_GET, .handler = get_events},
        {.uri = "/frames", .method = HTTP_GET, .handler = get_frames},
        {.uri = "/speed", .method = HTTP_POST, .handler = post_speed},
        {.uri = "/pair", .method = HTTP_POST, .handler = post_pair},
        {.uri = "/ota", .method = HTTP_POST, .handler = post_ota},
    };
    for (size_t i = 0; i < sizeof uris / sizeof *uris; i++)
        ESP_ERROR_CHECK(httpd_register_uri_handler(srv, &uris[i]));
    xTaskCreate(radio_task, "radio", 4096, NULL, 4, NULL);
}
