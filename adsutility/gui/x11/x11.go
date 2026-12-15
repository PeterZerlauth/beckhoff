//go:build linux

// Package x11 presents a gui.Frame on an X11 window and translates X events
// into gui.Input — the backend half of the AdsUtil GUI, in the spirit of the
// RAD Debugger's os/gfx layer: raw Xlib, no toolkit.
package x11

/*
#cgo LDFLAGS: -lX11
#include <X11/Xlib.h>
#include <X11/Xutil.h>
#include <X11/keysym.h>
#include <stdlib.h>
#include <string.h>
#include <sys/select.h>

// cgo represents C unions as opaque byte arrays, so every XEvent field read
// goes through these accessors.

// XDestroyImage is a macro; wrap it so cgo sees a real function.
static int adsutil_destroy_image(XImage *x) { return XDestroyImage(x); }

// DefaultDepth is a macro; wrap it so cgo sees a real function.
static int adsutil_default_depth(Display *dpy, int screen) { return DefaultDepth(dpy, screen); }

static int adsutil_event_type(const XEvent *e) { return e->type; }
static int adsutil_configure_width(const XEvent *e) { return e->xconfigure.width; }
static int adsutil_configure_height(const XEvent *e) { return e->xconfigure.height; }
static unsigned long adsutil_client_message_type(const XEvent *e) { return e->xclient.message_type; }
static long adsutil_client_data0(const XEvent *e) { return e->xclient.data.l[0]; }
static unsigned int adsutil_button(const XEvent *e) { return e->xbutton.button; }
static int adsutil_motion_x(const XEvent *e) { return e->xmotion.x; }
static int adsutil_motion_y(const XEvent *e) { return e->xmotion.y; }

static int adsutil_key_lookup(const XEvent *e, char *buffer, int bufferSize,
		KeySym *keysym, XComposeStatus *status) {
	return XLookupString((XKeyEvent *)e, buffer, bufferSize, keysym, status);
}

// _NET_WM_NAME is a UTF-8 property; WM_NAME (STRING) mangles non-ASCII.
static void adsutil_set_title(Display *dpy, Window win, const char *title) {
	Atom netWmName = XInternAtom(dpy, "_NET_WM_NAME", False);
	Atom utf8 = XInternAtom(dpy, "UTF8_STRING", False);
	XChangeProperty(dpy, win, netWmName, utf8, 8, PropModeReplace,
		(const unsigned char *)title, (int)strlen(title));
}

static int adsutil_events_pending(Display *dpy) { return XPending(dpy); }

// adsutil_wait_event waits up to timeoutMs milliseconds for an event;
// it returns the select() result (0 on timeout).
static int adsutil_wait_event(Display *dpy, int timeoutMs) {
	fd_set readfds;
	FD_ZERO(&readfds);
	int fd = ConnectionNumber(dpy);
	FD_SET(fd, &readfds);
	struct timeval timeout;
	timeout.tv_sec = timeoutMs / 1000;
	timeout.tv_usec = (timeoutMs % 1000) * 1000;
	return select(fd + 1, &readfds, NULL, NULL, &timeout);
}
*/
import "C"

import (
	"errors"
	"unsafe"

	"github.com/PeterZerlauth/beckhoff/adsutility/gui"
)

// Run opens a window of the given size, renders the UI through draw for
// every frame and feeds input until the window closes. The pixel buffer is
// copied into C memory each frame (XImage keeps the pointer past the call).
// draw returns false when the UI asks to quit (the app's Close button).
// When ticking is non-nil and returns true, the backend redraws about 30
// times per second — while a background operation runs — instead of
// waiting for input events.
func Run(title string, width, height int, draw func(*gui.Frame) bool, ticking func() bool) error {
	display := C.XOpenDisplay(nil)
	if display == nil {
		return errors.New("x11: cannot open display")
	}
	defer C.XCloseDisplay(display)

	screen := C.XDefaultScreen(display)
	root := C.XRootWindow(display, screen)
	visual := C.XDefaultVisual(display, screen)
	depth := int(C.adsutil_default_depth(display, screen))

	var attributes C.XSetWindowAttributes
	attributes.event_mask = C.long(C.ExposureMask | C.ButtonPressMask |
		C.ButtonReleaseMask | C.PointerMotionMask | C.KeyPressMask | C.StructureNotifyMask)
	window := C.XCreateWindow(display, root, 0, 0, C.uint(width), C.uint(height),
		0, C.int(depth), C.InputOutput, visual, C.CWEventMask, &attributes)
	if window == 0 {
		return errors.New("x11: window creation failed")
	}
	defer func() {
		if window != 0 {
			C.XDestroyWindow(display, window)
		}
	}()

	cAtomName := C.CString("WM_DELETE_WINDOW")
	deleteAtom := C.XInternAtom(display, cAtomName, C.Bool(0))
	C.free(unsafe.Pointer(cAtomName))
	C.XSetWMProtocols(display, window, &deleteAtom, 1)
	cTitle := C.CString(title)
	C.XStoreName(display, window, cTitle)
	C.adsutil_set_title(display, window, cTitle)
	C.free(unsafe.Pointer(cTitle))

	// Map the window so the window manager shows it; the input hint lets
	// the WM route keyboard events to this window.
	var wmHints C.XWMHints
	wmHints.flags = C.long(C.InputHint)
	wmHints.input = C.Bool(1)
	C.XSetWMHints(display, window, &wmHints)
	C.XMapWindow(display, window)
	C.XFlush(display)

	gc := C.XCreateGC(display, window, 0, nil)
	if gc == nil {
		return errors.New("x11: GC creation failed")
	}
	defer C.XFreeGC(display, gc)

	// Pixel buffer in C memory (the XImage outlives the cgo call).
	// XDestroyImage frees the buffer, so no separate C.free is needed.
	var buffer unsafe.Pointer
	newImage := func(w, h int) (*C.XImage, error) {
		buf := C.malloc(C.size_t(w) * C.size_t(h) * 4)
		if buf == nil {
			return nil, errors.New("x11: pixel buffer allocation failed")
		}
		image := C.XCreateImage(display, visual, C.uint(depth), C.ZPixmap, 0,
			(*C.char)(buf), C.uint(w), C.uint(h), 32, 0)
		if image == nil {
			C.free(buf)
			return nil, errors.New("x11: XImage creation failed")
		}
		buffer = buf
		return image, nil
	}
	ximg, err := newImage(width, height)
	if err != nil {
		return err
	}
	defer func() { C.adsutil_destroy_image(ximg) }()

	font, err := gui.NewFont(15)
	if err != nil {
		return err
	}
	frame := gui.NewFrame(width, height, font, gui.DarkTheme())

	var input gui.Input
	mouseDown := false
	dirty := true
	var runErr error

	// handle processes one event; it reports whether the app should quit.
	handle := func(event *C.XEvent) bool {
		switch int(C.adsutil_event_type(event)) {
		case C.Expose:
			dirty = true
		case C.ConfigureNotify:
			newWidth := int(C.adsutil_configure_width(event))
			newHeight := int(C.adsutil_configure_height(event))
			if newWidth > 0 && newHeight > 0 && (newWidth != width || newHeight != height) {
				width, height = newWidth, newHeight
				// XDestroyImage frees the old pixel buffer with the image.
				C.adsutil_destroy_image(ximg)
				ximg, err = newImage(width, height)
				if err != nil {
					runErr = err
					return true
				}
				frame = gui.NewFrame(width, height, font, gui.DarkTheme())
				dirty = true
			}
		case C.ClientMessage:
			if C.adsutil_client_message_type(event) == C.ulong(deleteAtom) &&
				C.adsutil_client_data0(event) == C.long(deleteAtom) {
				return true
			}
		case C.KeyPress:
			if key, ok := translateKey(event); ok {
				input.Keys = append(input.Keys, key)
				dirty = true
			}
		case C.ButtonPress:
			switch C.adsutil_button(event) {
			case 1:
				mouseDown = true
				input.MousePressed = true
			case 4:
				input.Scroll++
			case 5:
				input.Scroll--
			}
			input.MouseDown = mouseDown
			dirty = true
		case C.ButtonRelease:
			if C.adsutil_button(event) == 1 {
				mouseDown = false
				input.MouseReleased = true
			}
			input.MouseDown = mouseDown
			dirty = true
		case C.MotionNotify:
			input.Mouse = gui.Point{
				X: int(C.adsutil_motion_x(event)),
				Y: int(C.adsutil_motion_y(event)),
			}
			dirty = true
		case C.DestroyNotify:
			return true
		}
		return false
	}

	for {
		if C.adsutil_events_pending(display) > 0 {
			var event C.XEvent
			C.XNextEvent(display, &event)
			if handle(&event) {
				return runErr
			}
			continue
		}
		if ticking != nil && ticking() {
			// An operation runs: wait for input or redraw on the tick.
			if C.adsutil_wait_event(display, 33) == 0 {
				dirty = true
			} else {
				var event C.XEvent
				C.XNextEvent(display, &event)
				if handle(&event) {
					return runErr
				}
				dirty = true
			}
		} else {
			// Idle: block until the next event.
			var event C.XEvent
			C.XNextEvent(display, &event)
			if handle(&event) {
				return runErr
			}
			dirty = true
		}
		if !dirty {
			continue
		}
		dirty = false
		frame.BeginFrame(input)
		if !draw(frame) {
			return nil
		}
		copy(unsafe.Slice((*uint32)(buffer), width*height), frame.Pixels())
		C.XPutImage(display, window, gc, ximg, 0, 0, 0, 0, C.uint(width), C.uint(height))
		input.MousePressed = false
		input.MouseReleased = false
		input.Scroll = 0
		input.Keys = input.Keys[:0]
	}
}

// translateKey converts an X key press into a gui key event.
func translateKey(event *C.XEvent) (gui.KeyEvent, bool) {
	var buffer [16]C.char
	var keysym C.KeySym
	var composeStatus C.XComposeStatus
	length := C.adsutil_key_lookup(event, &buffer[0], C.int(len(buffer)-1), &keysym, &composeStatus)
	if length > 0 {
		text := C.GoBytes(unsafe.Pointer(&buffer[0]), length)
		for _, r := range string(text) {
			if r != 0 {
				return gui.KeyEvent{Rune: r}, true
			}
		}
	}
	switch uint32(keysym) {
	case C.XK_Return, C.XK_KP_Enter:
		return gui.KeyEvent{Key: gui.KeyEnter}, true
	case C.XK_Escape:
		return gui.KeyEvent{Key: gui.KeyEscape}, true
	case C.XK_Tab:
		return gui.KeyEvent{Key: gui.KeyTab}, true
	case C.XK_BackSpace:
		return gui.KeyEvent{Key: gui.KeyBackspace}, true
	case C.XK_Delete:
		return gui.KeyEvent{Key: gui.KeyDelete}, true
	case C.XK_Left:
		return gui.KeyEvent{Key: gui.KeyLeft}, true
	case C.XK_Right:
		return gui.KeyEvent{Key: gui.KeyRight}, true
	case C.XK_Up:
		return gui.KeyEvent{Key: gui.KeyUp}, true
	case C.XK_Down:
		return gui.KeyEvent{Key: gui.KeyDown}, true
	case C.XK_Home:
		return gui.KeyEvent{Key: gui.KeyHome}, true
	case C.XK_End:
		return gui.KeyEvent{Key: gui.KeyEnd}, true
	case C.XK_Prior:
		return gui.KeyEvent{Key: gui.KeyPageUp}, true
	case C.XK_Next:
		return gui.KeyEvent{Key: gui.KeyPageDown}, true
	}
	return gui.KeyEvent{}, false
}
