// A window for the tests of sckit to capture. It is one color all over,
// the next of six every fifth of a second, and takes the size that a
// line "size WIDTH HEIGHT" on its standard input names. It ends with
// its standard input.
//
//	clang -fobjc-arc -framework Cocoa window.m -o window

#import <Cocoa/Cocoa.h>

@interface Delegate : NSObject <NSApplicationDelegate>
@property(strong) NSWindow *window;
@property(strong) NSArray<NSColor *> *colors;
@property NSInteger n;
@end

@implementation Delegate
- (void)applicationDidFinishLaunching:(NSNotification *)note {
	// Red, green, blue, yellow, magenta, cyan: the order the tests know.
	self.colors = @[
		[NSColor colorWithSRGBRed:1 green:0 blue:0 alpha:1],
		[NSColor colorWithSRGBRed:0 green:1 blue:0 alpha:1],
		[NSColor colorWithSRGBRed:0 green:0 blue:1 alpha:1],
		[NSColor colorWithSRGBRed:1 green:1 blue:0 alpha:1],
		[NSColor colorWithSRGBRed:1 green:0 blue:1 alpha:1],
		[NSColor colorWithSRGBRed:0 green:1 blue:1 alpha:1],
	];
	self.window = [[NSWindow alloc] initWithContentRect:NSMakeRect(120, 120, 400, 300)
	                                          styleMask:NSWindowStyleMaskBorderless
	                                            backing:NSBackingStoreBuffered
	                                              defer:NO];
	self.window.title = @"ggvd-test-window";
	self.window.level = NSFloatingWindowLevel;
	self.window.opaque = YES;
	self.window.hasShadow = NO;
	self.window.backgroundColor = self.colors[0];
	[self.window orderFrontRegardless];
	[NSTimer scheduledTimerWithTimeInterval:0.2
	                                repeats:YES
	                                  block:^(NSTimer *timer) {
		                                  self.n++;
		                                  self.window.backgroundColor = self.colors[self.n % self.colors.count];
		                                  [self.window displayIfNeeded];
	                                  }];
	NSFileHandle *input = [NSFileHandle fileHandleWithStandardInput];
	input.readabilityHandler = ^(NSFileHandle *handle) {
		NSData *data = handle.availableData;
		if (data.length == 0) {
			handle.readabilityHandler = nil;
			dispatch_async(dispatch_get_main_queue(), ^{
				[NSApp terminate:nil];
			});
			return;
		}
		NSString *text = [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding];
		for (NSString *line in [text componentsSeparatedByString:@"\n"]) {
			int width = 0, height = 0;
			if (sscanf(line.UTF8String, "size %d %d", &width, &height) != 2) {
				continue;
			}
			dispatch_async(dispatch_get_main_queue(), ^{
				// The top left corner stays where it is.
				NSRect frame = self.window.frame;
				frame.origin.y += frame.size.height - height;
				frame.size = NSMakeSize(width, height);
				[self.window setFrame:frame display:YES];
				printf("size %d %d\n", width, height);
				fflush(stdout);
			});
		}
	};
	printf("ready\n");
	fflush(stdout);
}
@end

int main(void) {
	@autoreleasepool {
		NSApplication *app = [NSApplication sharedApplication];
		[app setActivationPolicy:NSApplicationActivationPolicyAccessory];
		Delegate *delegate = [Delegate new];
		app.delegate = delegate;
		[app run];
	}
	return 0;
}
