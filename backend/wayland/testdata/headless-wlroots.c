/*
 * Test-only independent native wlroots compositor (0.18). Runtime SDK is pure
 * Go; this fixture is never built or shipped as a backend dependency.
 * Client fd 3 is an already connected AF_UNIX SOCK_STREAM socketpair end.
 * Deliberately creates no public socket, opens no physical device, and logs
 * actual wlroots virtual input callbacks. All pixels are synthetic rectangles.
 */
#define WLR_USE_UNSTABLE
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <stdint.h>
#include <string.h>
#include <wlr/types/wlr_data_control_v1.h>
#include <wlr/types/wlr_data_device.h>
#include <wayland-server-core.h>
#include <wlr/backend/headless.h>
#include <wlr/render/allocator.h>
#include <wlr/render/pixman.h>
#include <wlr/types/wlr_output.h>
#include <wlr/types/wlr_scene.h>
#include <wlr/types/wlr_screencopy_v1.h>
#include <wlr/types/wlr_seat.h>
#include <wlr/types/wlr_virtual_pointer_v1.h>
#include <wlr/types/wlr_virtual_keyboard_v1.h>
#include <xkbcommon/xkbcommon.h>

static struct wl_display *display;
static struct wlr_scene_output *scene_output;
static struct wlr_scene_rect *patch;
static struct wlr_output *output;
static struct wlr_seat *fixture_seat;
static struct wl_listener clipboard_request;
static struct wl_listener output_frame,client_destroy,new_pointer,new_keyboard;
static struct wl_listener pointer_motion,pointer_button,pointer_axis;
struct fixture_keyboard { struct wl_listener key; struct wlr_keyboard *keyboard; };

static void die(const char *what){fprintf(stderr,"fixture: %s failed\n",what);exit(1);}
static void frame(struct wl_listener *listener,void *data){
 (void)listener;(void)data;
 if(!wlr_scene_output_commit(scene_output,NULL))die("render");
}
static void closed(struct wl_listener *listener,void *data){
 (void)listener;(void)data;
 wl_display_terminate(display);
}
static void motion(struct wl_listener *listener,void *data){
 (void)listener;
 struct wlr_pointer_motion_absolute_event *ev=data;
 printf("ABS %.3f %.3f\n",ev->x,ev->y);fflush(stdout);
}
static void button(struct wl_listener *listener,void *data){
 (void)listener;
 struct wlr_pointer_button_event *ev=data;
 printf("BUTTON %u %u\n",ev->button,ev->state);fflush(stdout);
}
static void axis(struct wl_listener *listener,void *data){
 (void)listener;
 struct wlr_pointer_axis_event *ev=data;
 printf("AXIS %d %.3f %d\n",ev->orientation,ev->delta,ev->delta_discrete);fflush(stdout);
}
static void key(struct wl_listener *listener,void *data){
 struct fixture_keyboard *k=wl_container_of(listener,k,key);
 struct wlr_keyboard_key_event *ev=data;
 printf("KEY %u %u\n",ev->keycode,ev->state);fflush(stdout);
 if(ev->state==1 && k->keyboard->keymap){
  const xkb_keysym_t *symbols=NULL;
  int n=xkb_keymap_key_get_syms_by_level(k->keyboard->keymap,ev->keycode+8,0,0,&symbols);
  if(n==1 && symbols[0]>=0x01000100 && symbols[0]<=0x0110ffff){printf("UNICODE %08x\n",symbols[0]);fflush(stdout);}
 }
 if(ev->keycode==30 && ev->state==1){
  const float green[]={0,1,0,1};
  wlr_scene_rect_set_color(patch,green);
  wlr_output_schedule_frame(output);
 }
}
static void pointer(struct wl_listener *listener,void *data){
 (void)listener;
 struct wlr_virtual_pointer_v1_new_pointer_event *ev=data;
 struct wlr_pointer *p=&ev->new_pointer->pointer;
 pointer_motion.notify=motion;
 wl_signal_add(&p->events.motion_absolute,&pointer_motion);
 pointer_button.notify=button;
 wl_signal_add(&p->events.button,&pointer_button);
 pointer_axis.notify=axis;
 wl_signal_add(&p->events.axis,&pointer_axis);
}
static void keyboard(struct wl_listener *listener,void *data){
 (void)listener;
 struct wlr_virtual_keyboard_v1 *ev=data;
 struct fixture_keyboard *k=calloc(1,sizeof(*k));if(!k)die("keyboard fixture");
 k->keyboard=&ev->keyboard;k->key.notify=key;
 wl_signal_add(&ev->keyboard.events.key,&k->key);
}
static void clipboard_set(struct wl_listener *listener,void *data){
 (void)listener;struct wlr_seat_request_set_selection_event *ev=data;
 wlr_seat_set_selection(fixture_seat,ev->source,ev->serial);
}
int main(int argc,char **argv){
 display=wl_display_create();if(!display)die("wl_display_create");
 struct wl_event_loop *loop=wl_display_get_event_loop(display);
 struct wlr_backend *backend=wlr_headless_backend_create(loop);if(!backend)die("headless backend");
 struct wlr_renderer *renderer=wlr_pixman_renderer_create();if(!renderer)die("pixman renderer");
 if(!wlr_renderer_init_wl_display(renderer,display))die("renderer display");
 struct wlr_allocator *allocator=wlr_allocator_autocreate(backend,renderer);if(!allocator)die("allocator");
 struct wlr_scene *scene=wlr_scene_create();if(!scene)die("scene");
 const float bg[]={0.10f,0.16f,0.28f,1.0f};
 const float red[]={1,0,0,1};
 wlr_scene_rect_create(&scene->tree,320,240,bg);
 patch=wlr_scene_rect_create(&scene->tree,64,48,red);
 wlr_scene_node_set_position(&patch->node,40,32);
 output=wlr_headless_add_output(backend,320,240);if(!output)die("output");
 if(!wlr_output_init_render(output,allocator,renderer))die("output init");
 struct wlr_output_state state;
 wlr_output_state_init(&state);wlr_output_state_set_enabled(&state,true);
 if(!wlr_output_commit_state(output,&state))die("output mode");
 wlr_output_state_finish(&state);
 scene_output=wlr_scene_output_create(scene,output);if(!scene_output)die("scene output");
 output_frame.notify=frame;wl_signal_add(&output->events.frame,&output_frame);
 wlr_output_create_global(output,display);
 if(!wlr_screencopy_manager_v1_create(display))die("screencopy manager");
 struct wlr_seat *seat=wlr_seat_create(display,"vaala-test");if(!seat)die("seat");
 fixture_seat=seat;clipboard_request.notify=clipboard_set;wl_signal_add(&seat->events.request_set_selection,&clipboard_request);
 wlr_seat_set_capabilities(seat,WL_SEAT_CAPABILITY_POINTER|WL_SEAT_CAPABILITY_KEYBOARD);
 if(!wlr_data_device_manager_create(display) || !wlr_data_control_manager_v1_create(display))die("clipboard manager");
 struct wlr_virtual_pointer_manager_v1 *pm=wlr_virtual_pointer_manager_v1_create(display);if(!pm)die("pointer manager");
 new_pointer.notify=pointer;wl_signal_add(&pm->events.new_virtual_pointer,&new_pointer);
 struct wlr_virtual_keyboard_manager_v1 *km=wlr_virtual_keyboard_manager_v1_create(display);if(!km)die("keyboard manager");
 new_keyboard.notify=keyboard;wl_signal_add(&km->events.new_virtual_keyboard,&new_keyboard);
 if(argc>1 && strcmp(argv[1],"socket")==0){
  if(wl_display_add_socket(display,"vaala-test")!=0)die("private test socket");
 }else{
  struct wl_client *client=wl_client_create(display,3);if(!client)die("passed client");
  client_destroy.notify=closed;wl_client_add_destroy_listener(client,&client_destroy);
  if(argc>1 && strcmp(argv[1],"clipboard")==0 && !wl_client_create(display,4))die("clipboard peer");
 }
 if(!wlr_backend_start(backend))die("backend start");
 wlr_output_schedule_frame(output);
 wl_display_run(display);
 wl_display_destroy_clients(display);
 wl_display_destroy(display);
 return 0;
}
