PROGRAM Control
(* A small transfer station: pump P101 fills tank T101 between two levels;
   mixer P102 runs while P101 runs. A start that gets no feedback is a
   FailToStart. *)
VAR_EXTERNAL
    P101 : Motor;
    P102 : Motor;
    LIT101 : Analog;
    FIT101 : Analog;
    StartLevel : REAL;
    StopLevel : REAL;
    HiLevel : REAL;
    ControlDtS : REAL;
END_VAR
VAR
    p101Wait : REAL;
    want : BOOL;
END_VAR

LIT101.Hi := LIT101.Value > HiLevel;

(* the pump's run request, sealed in between the two levels *)
IF P101.StartCmd THEN
    want := TRUE;
    P101.StartCmd := FALSE;
END_IF;
IF P101.StopCmd OR P101.Fault OR LIT101.Value > StopLevel THEN
    want := FALSE;
    P101.StopCmd := FALSE;
ELSIF LIT101.Value < StartLevel AND NOT P101.Fault THEN
    want := TRUE;
END_IF;

(* the PLC's run state follows the request; no feedback in 5 s is a failed start *)
P101.Running := want;
IF want AND NOT P101.RunFeedback THEN
    p101Wait := p101Wait + ControlDtS;
ELSE
    p101Wait := 0.0;
END_IF;
P101.FailToStart := p101Wait > 5.0;

(* the mixer follows the pump *)
P102.Running := P101.Running AND NOT P102.Fault;
P102.StartCmd := FALSE;
P102.StopCmd := FALSE;
END_PROGRAM
