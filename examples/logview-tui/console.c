#include "console.h"

typedef unsigned long DWORD;
typedef unsigned short WCHAR;
typedef short SHORT;
typedef void *HANDLE;

typedef struct {
  SHORT x, y;
} Coord;

typedef struct {
  SHORT left, top, right, bottom;
} Window;

typedef struct {
  Coord size, cursor;
  unsigned short attributes;
  Window window;
  Coord maximum_size;
} BufferInfo;

typedef struct {
  unsigned short type;
  unsigned short padding;
  int down;
  unsigned short repeat, vk, scan;
  WCHAR character;
  DWORD modifiers;
} InputRecord;

#define WIN extern __declspec(dllimport)
WIN HANDLE GetStdHandle(DWORD);
WIN int GetConsoleMode(HANDLE, DWORD *);
WIN int SetConsoleMode(HANDLE, DWORD);
WIN int GetConsoleScreenBufferInfo(HANDLE, BufferInfo *);
WIN int GetNumberOfConsoleInputEvents(HANDLE, DWORD *);
WIN int ReadConsoleInputW(HANDLE, InputRecord *, DWORD, DWORD *);
WIN int WriteConsoleW(HANDLE, const WCHAR *, DWORD, DWORD *, void *);
WIN int MultiByteToWideChar(unsigned int, DWORD, const char *, int, WCHAR *, int);

static HANDLE input, output;
static DWORD input_mode, output_mode;
static unsigned short high_surrogate;
static unsigned short repeat_left;
static int repeated_key;

int console_open(void) {
  input = GetStdHandle((DWORD)-10);
  output = GetStdHandle((DWORD)-11);
  if (!GetConsoleMode(input, &input_mode) || !GetConsoleMode(output, &output_mode))
    return 0;
  // Leave raw key records in the console queue, including Ctrl+C, and
  // enable VT interpretation of the program's drawing commands.
  if (!SetConsoleMode(input, input_mode & ~(1UL | 2UL | 4UL | 512UL)))
    return 0;
  if (!SetConsoleMode(output, output_mode | 1UL | 4UL)) {
    SetConsoleMode(input, input_mode);
    return 0;
  }
  return 1;
}

void console_close(void) {
  SetConsoleMode(output, output_mode);
  SetConsoleMode(input, input_mode);
}

int console_size(void) {
  BufferInfo info;
  if (!GetConsoleScreenBufferInfo(output, &info))
    return 0;
  return ((info.window.bottom - info.window.top + 1) << 16) |
      (info.window.right - info.window.left + 1);
}

int console_key(void) {
  if (repeat_left) {
    --repeat_left;
    return repeated_key;
  }
  for (int skipped = 0; skipped < 32; ++skipped) {
    DWORD count = 0;
    InputRecord event;
    if (!GetNumberOfConsoleInputEvents(input, &count) || !count ||
        !ReadConsoleInputW(input, &event, 1, &count) || !count)
      return -1;
    if (event.type != 1 || !event.down)
      continue;

    int key;
    switch (event.vk) {
      case 0x26: key = -2; break; // VK_UP
      case 0x28: key = -3; break; // VK_DOWN
      case 0x21: key = -4; break; // VK_PRIOR
      case 0x22: key = -5; break; // VK_NEXT
      case 0x23: key = -6; break; // VK_END
      default:
        key = event.character;
        if (key >= 0xd800 && key <= 0xdbff) {
          high_surrogate = (unsigned short)key;
          continue;
        }
        if (key >= 0xdc00 && key <= 0xdfff && high_surrogate) {
          key = 0x10000 + ((high_surrogate - 0xd800) << 10) + key - 0xdc00;
        }
        high_surrogate = 0;
        if (!key)
          continue;
    }
    repeat_left = event.repeat ? event.repeat - 1 : 0;
    repeated_key = key;
    return key;
  }
  return -1;
}

int console_write(const char *text) {
  static WCHAR wide[32768];
  int n = MultiByteToWideChar(65001, 8, text, -1, wide, 32768);
  DWORD written = 0;
  return n > 0 && WriteConsoleW(output, wide, (DWORD)(n - 1), &written, 0) &&
      written == (DWORD)(n - 1);
}

WIN DWORD WaitForSingleObject(HANDLE, DWORD);

// The handle signals as soon as the console queues input. The timeout
// bounds how long a new file append waits when the user is idle.
void console_wait(void) {
  WaitForSingleObject(input, 12);
}
