//go:build darwin

package notify

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Foundation -framework UserNotifications
#import <Foundation/Foundation.h>
#import <UserNotifications/UserNotifications.h>
#include <stdlib.h>
#include <dispatch/dispatch.h>

// cqNotifyAvailable reports whether the process runs inside an app bundle with a
// bundle identifier — a prerequisite for UNUserNotificationCenter, which throws
// for a bare (non-bundled) executable. A bare dev binary returns 0, so callers
// fall back to osascript.
static int cqNotifyAvailable(void) {
    NSString *bid = [[NSBundle mainBundle] bundleIdentifier];
    return (bid != nil && [bid length] > 0) ? 1 : 0;
}

// cqRequestNotifyAuth asks for notification permission (the one-time prompt).
// Best-effort and asynchronous; safe to call at startup.
static void cqRequestNotifyAuth(void) {
    @try {
        UNUserNotificationCenter *c = [UNUserNotificationCenter currentNotificationCenter];
        [c requestAuthorizationWithOptions:(UNAuthorizationOptionAlert | UNAuthorizationOptionSound)
                         completionHandler:^(BOOL granted, NSError *e){ (void)granted; (void)e; }];
    } @catch (NSException *ex) { (void)ex; }
}

// cqAuthorizationStatus reports whether macOS will actually show this app's
// notifications. A "denied" app can post all it likes: the record is stored and
// presented as none, with nothing on screen.
static const char *cqAuthorizationStatus(void) {
    @try {
        __block const char *status = "unknown";
        dispatch_semaphore_t sem = dispatch_semaphore_create(0);
        [[UNUserNotificationCenter currentNotificationCenter]
            getNotificationSettingsWithCompletionHandler:^(UNNotificationSettings *s){
                switch (s.authorizationStatus) {
                    case UNAuthorizationStatusNotDetermined: status = "not_determined"; break;
                    case UNAuthorizationStatusDenied:        status = "denied";         break;
                    case UNAuthorizationStatusAuthorized:    status = "authorized";     break;
                    case UNAuthorizationStatusProvisional:   status = "provisional";    break;
                    default:                                 status = "unknown";        break;
                }
                dispatch_semaphore_signal(sem);
            }];
        if (dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, 2LL * NSEC_PER_SEC)) != 0) {
            return "unknown";
        }
        return status;
    } @catch (NSException *ex) { (void)ex; return "unknown"; }
}

// cqPostNotification posts a notification through the app bundle so it carries
// the app's icon. The inbox id and the click target (artifact, run or link)
// travel along in the userInfo, where the window app picks them up when the
// user clicks the notification (the keys are kept in sync with the cq*Key
// constants in cmd/dispatchqapp/notifyclick_cocoa.m). Returns 0 on success,
// non-zero on failure.
static void cqPutInfo(NSMutableDictionary *info, NSString *key, const char *value) {
    if (value && value[0] != '\0') {
        info[key] = [NSString stringWithUTF8String:value];
    }
}

// The levels cqPostNotification takes, kept in sync with nativeLevel.
enum { cqLevelNormal = 0, cqLevelLow = 1, cqLevelHigh = 2 };

static int cqPostNotification(int level, const char *ctitle, const char *cbody, const char *cid,
                              const char *cartifact, const char *crun, const char *curl) {
    @try {
        UNUserNotificationCenter *c = [UNUserNotificationCenter currentNotificationCenter];
        UNMutableNotificationContent *content = [[UNMutableNotificationContent alloc] init];
        content.title = [NSString stringWithUTF8String:(ctitle ? ctitle : "")];
        content.body  = [NSString stringWithUTF8String:(cbody ? cbody : "")];
        // Low goes to Notification Center without a banner or a sound. High asks
        // to break through Focus, which macOS grants only to an app signed with
        // the time-sensitive entitlement; an ad-hoc signed build (what is
        // released today) cannot carry it, and is shown like normal instead.
        if (level != cqLevelLow) {
            content.sound = [UNNotificationSound defaultSound];
        }
        if (@available(macOS 12.0, *)) {
            if (level == cqLevelLow) {
                content.interruptionLevel = UNNotificationInterruptionLevelPassive;
            } else if (level == cqLevelHigh) {
                content.interruptionLevel = UNNotificationInterruptionLevelTimeSensitive;
            }
        }
        NSMutableDictionary *info = [NSMutableDictionary dictionary];
        cqPutInfo(info, @"cq_notification", cid);
        cqPutInfo(info, @"cq_artifact", cartifact);
        cqPutInfo(info, @"cq_run", crun);
        cqPutInfo(info, @"cq_url", curl);
        if ([info count] > 0) {
            content.userInfo = info;
        }
        UNNotificationRequest *req =
            [UNNotificationRequest requestWithIdentifier:[[NSUUID UUID] UUIDString]
                                                 content:content
                                                 trigger:nil];
        __block int rc = 0;
        dispatch_semaphore_t sem = dispatch_semaphore_create(0);
        [c addNotificationRequest:req withCompletionHandler:^(NSError *e){
            if (e) { rc = 2; }
            dispatch_semaphore_signal(sem);
        }];
        dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, 2LL * NSEC_PER_SEC));
        return rc;
    } @catch (NSException *ex) { (void)ex; return 1; }
}
*/
import "C"

import (
	"fmt"
	"unsafe"
)

func nativeNotifyAvailable() bool { return C.cqNotifyAvailable() == 1 }

func requestNativeAuth() { C.cqRequestNotifyAuth() }

func nativeAuthorizationStatus() string { return C.GoString(C.cqAuthorizationStatus()) }

// nativeLevel is p as cqPostNotification takes it. macOS has nothing above
// time-sensitive without Apple's critical-alert entitlement, so high and
// urgent differ only in the title's mark.
func nativeLevel(p Priority) C.int {
	switch {
	case p == PriorityLow:
		return C.cqLevelLow
	case p.elevated():
		return C.cqLevelHigh
	default:
		return C.cqLevelNormal
	}
}

func postNativeNotification(n Notification) error {
	cstr := func(v string) *C.char { return C.CString(v) }
	ct, cb := cstr(markedTitle(n)), cstr(n.Message)
	ci, ca, cr, cu := cstr(n.ID), cstr(n.ArtifactID), cstr(n.RunID), cstr(n.URL)
	defer func() {
		for _, p := range []*C.char{ct, cb, ci, ca, cr, cu} {
			C.free(unsafe.Pointer(p))
		}
	}()
	if rc := C.cqPostNotification(nativeLevel(n.Priority), ct, cb, ci, ca, cr, cu); rc != 0 {
		return fmt.Errorf("native notification failed (rc=%d)", int(rc))
	}
	return nil
}
