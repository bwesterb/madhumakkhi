#include "radio.h"

#include <string.h>

#include "driver/gpio.h"
#include "driver/spi_master.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "freertos/task.h"

enum { SCK = 18, MOSI = 23, MISO = 19, CSN = 17, CD = 33, CE = 27, PWR = 26, TXEN = 25,
       DR_PIN = 32 }; // optional: high while status has DR

// SPI instructions
enum { W_CONFIG = 0x00, R_CONFIG = 0x10, W_TX_PAYLOAD = 0x20, W_TX_ADDRESS = 0x22,
       R_RX_PAYLOAD = 0x24, NOP = 0xff };

// Status register: data ready, address match
enum { DR = 1 << 5, AM = 1 << 7 };

#define POLL_MS 10 // without the DR wire; the radio holds a frame until we read it

static spi_device_handle_t spi;
static bool wired;               // DR_PIN follows DR
static SemaphoreHandle_t ready;  // DR rose: for who uses the radio,
static TaskHandle_t idler;       // and for who waits in radio_idle

static void on_dr(void *arg)
{
    (void)arg;
    BaseType_t woken = pdFALSE;
    xSemaphoreGiveFromISR(ready, &woken);
    if (idler)
        vTaskNotifyGiveFromISR(idler, &woken);
    portYIELD_FROM_ISR(woken);
}

// Sends cmd and n bytes from out (or zeroes), returns the status register.
static uint8_t xfer(uint8_t cmd, const uint8_t *out, uint8_t *in, size_t n)
{
    uint8_t tx[1 + FRAME_LEN] = {cmd}, rx[1 + FRAME_LEN] = {0};
    if (out)
        memcpy(tx + 1, out, n);
    spi_transaction_t t = {.length = 8 * (n + 1), .tx_buffer = tx, .rx_buffer = rx};
    ESP_ERROR_CHECK(spi_device_polling_transmit(spi, &t));
    if (in)
        memcpy(in, rx + 1, n);
    return rx[0];
}

static void standby(void)
{
    gpio_set_level(CE, 0);
    gpio_set_level(TXEN, 0);
}

static void listen(void)
{
    gpio_set_level(TXEN, 0);
    gpio_set_level(CE, 1);
}

bool radio_set_address(uint32_t addr)
{
    uint8_t a[4] = {addr, addr >> 8, addr >> 16, addr >> 24}, back[10];
    const uint8_t config[10] = {
        118,                    // channel: 2 * (422.4 + 11.8) = 868.4 MHz
        0x0e,                   // 868 MHz band, 10 dBm, no auto-retransmit
        0x44,                   // 4-byte addresses
        FRAME_LEN, FRAME_LEN,   // RX and TX payload
        a[0], a[1], a[2], a[3], // address to listen on
        0xd8,                   // CRC16, 16 MHz crystal, no clock output
    };
    standby();
    xfer(W_CONFIG, config, NULL, sizeof config);
    xfer(W_TX_ADDRESS, a, NULL, sizeof a);
    xfer(R_CONFIG, NULL, back, sizeof back);
    listen();
    return !memcmp(config, back, sizeof back);
}

bool radio_init(void)
{
    gpio_config_t out = {.pin_bit_mask = 1ULL << CE | 1ULL << PWR | 1ULL << TXEN,
                         .mode = GPIO_MODE_OUTPUT};
    gpio_config_t in = {.pin_bit_mask = 1ULL << CD, .mode = GPIO_MODE_INPUT,
                        .pull_down_en = GPIO_PULLDOWN_ENABLE};
    gpio_config_t dr = {.pin_bit_mask = 1ULL << DR_PIN, .mode = GPIO_MODE_INPUT,
                        .pull_down_en = GPIO_PULLDOWN_ENABLE, .intr_type = GPIO_INTR_POSEDGE};
    ESP_ERROR_CHECK(gpio_config(&out));
    ESP_ERROR_CHECK(gpio_config(&in));
    ready = xSemaphoreCreateBinary();
    ESP_ERROR_CHECK(gpio_config(&dr));
    ESP_ERROR_CHECK(gpio_install_isr_service(0));
    ESP_ERROR_CHECK(gpio_isr_handler_add(DR_PIN, on_dr, NULL));
    standby();
    gpio_set_level(PWR, 1);
    vTaskDelay(pdMS_TO_TICKS(10)); // needs 3 ms to wake up

    spi_bus_config_t bus = {.sclk_io_num = SCK, .mosi_io_num = MOSI, .miso_io_num = MISO,
                            .quadwp_io_num = -1, .quadhd_io_num = -1};
    spi_device_interface_config_t dev = {.clock_speed_hz = 1000000, .spics_io_num = CSN,
                                         .queue_size = 1};
    ESP_ERROR_CHECK(spi_bus_initialize(SPI3_HOST, &bus, SPI_DMA_DISABLED));
    ESP_ERROR_CHECK(spi_bus_add_device(SPI3_HOST, &dev, &spi));
    return radio_set_address(0xa55a5aa5);
}

bool radio_send(const uint8_t frame[FRAME_LEN])
{
    // Wait for our turn; CD only works while listening
    listen();
    for (int i = 0; gpio_get_level(CD); i++) {
        if (i == 2000)
            return false;
        vTaskDelay(1);
    }

    standby();
    xfer(W_TX_PAYLOAD, frame, NULL, FRAME_LEN);
    gpio_set_level(TXEN, 1);
    gpio_set_level(CE, 1);
    bool sent = false;
    for (int i = 0; i < 50 && !sent; i++) { // takes ~5 ms
        vTaskDelay(1);
        sent = xfer(NOP, NULL, NULL, 0) & DR;
    }
    if (sent)
        wired = gpio_get_level(DR_PIN);
    listen();
    return sent;
}

bool radio_recv(uint8_t frame[FRAME_LEN], int timeout_ms)
{
    int64_t end = esp_timer_get_time() + timeout_ms * 1000LL;
    for (;;) {
        // Both set: a frame for our network with a good CRC
        if ((xfer(NOP, NULL, NULL, 0) & (DR | AM)) == (DR | AM)) {
            xfer(R_RX_PAYLOAD, NULL, frame, FRAME_LEN);
            return true;
        }
        int left = (end - esp_timer_get_time()) / 1000;
        if (left <= 0)
            return false;
        xSemaphoreTake(ready, pdMS_TO_TICKS(wired || left < POLL_MS ? left : POLL_MS));
    }
}

void radio_idle(int max_ms)
{
    idler = xTaskGetCurrentTaskHandle();
    ulTaskNotifyTake(pdTRUE, pdMS_TO_TICKS(wired ? max_ms : POLL_MS));
}

bool radio_wired(void) { return wired; }
