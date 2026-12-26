#!/usr/bin/env python3
"""Summarize phase latency, age, delivery count and recovery from JSON reports."""
import json
import math
import sys
from pathlib import Path

def percentile(values, p):
    if not values:
        return None
    values=sorted(values)
    return round(values[max(0, math.ceil(len(values)*p)-1)], 2)

def summarize(path):
    d=json.loads(path.read_text())
    print(path.name, f"{len(d['Frames'])+1}/{d['Produced']} pictures",
          f"{len(d['Inputs'])} ordered input transitions", f"{d['DownBytes']} down bytes")
    for phase in ["good","weak","stall","recovery"]:
        frames=[x for x in d["Frames"] if x["Phase"]==phase]
        events=[x for x in d["Inputs"] if x["Phase"]==phase]
        ages=[x["AgeMS"] for x in frames]
        inputs=[x["LatencyMS"] for x in events]
        print(f"  {phase:8} frames={len(frames):3} age_p50/p95/p99={tuple(percentile(ages,p) for p in (.50,.95,.99))}"
              f" input={len(events):3} p50/p95/p99={tuple(percentile(inputs,p) for p in (.50,.95,.99))}")
    print("  fresh_after_recovery_ms",d.get("FreshAfterRecoveryMS"),
          "final_age_ms",d.get("FinalAgeMS"))

if __name__=="__main__":
    for arg in sys.argv[1:]:
        summarize(Path(arg))
